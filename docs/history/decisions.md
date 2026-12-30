# Freeside plan decision history

The full decisions log of every plan revision, verbatim, including revisions never committed to this repository (2, 3, 5, and 6 were superseded before commit). docs/plan.md's Section 13 carries only the current revision's changes; this file is the archaeology. Grep it when re-litigating; promote to docs/decisions/ ADRs on first re-litigation, citing the revision entry here. The design dialogue behind these revisions included six external design reviews, adjudicated turn by turn; the raw review texts may optionally live in docs/reviews/.

Deciders are named in parentheses throughout. Revisions 1 through 7 were produced 2026-07-13.

---

## Revision 1 (committed as the initial docs/plan.md)


1. **Daemon owns all state; clients are thin.** Enables second clients for free; state in an app was the named failure mode.
2. **GitHub is the system of record and review surface.** Freeside never rebuilds review; "final review without reading diffs" was rejected as vibes.
3. **Chat authors artifacts; the engine executes artifacts.** Workflows as conversation-resident state was rejected as rebuilding manual looping with extra steps.
4. **Elaboration lives in vendor apps for now; artifacts flow in.** Halves early UI scope.
5. **ACP is the session interface**; adapters are external subprocesses; per-adapter contract tests required. Codex's app-server may warrant a custom adapter if its ACP adapter underdelivers on steering.
6. **Gates split: between-stage (daemon-native) and in-session (ACP request_permission).** Blocking a live container for hours on a human was rejected.
7. **Go daemon, SwiftUI clients, OpenAPI boundary.** Conditional on the SwiftUI choice; a web-stack client would have flipped this to TS. Revisit only if daemon-side agent extensibility proves painful in practice.
8. **Apple container runtime, ephemeral mode only, Docker-swappable.** Container machines excluded for agents (home-dir mount).
9. **Egress enforced outside the guest.** In-guest firewalls demonstrated subvertible by agents.
10. **Subscription usage only via vendor CLIs as black boxes.** ToS constraint; also kills clean automatic fallback, hence manual routing.
11. **SQLite + Litestream; durability by authority placement, not engine choice.**
12. **Elaborator role merges triage + repro + spec.** Repro context improves specs; handoffs waste it.
13. **Verification defines "done"; devlogs are claims requiring evidence pointers.**
14. **Plan changes are gated like code.** The core defense against comprehension drift.
15. **Personal-tool scope; product option preserved but never load-bearing.**


---

## Revision 2 (superseded before commit)


Held from v1: daemon owns workflow state, clients thin; GitHub owns source, review, merge; chat authors artifacts, engine executes artifacts; between-stage gates daemon-native; Go daemon (rationale corrected: no goroutine fault isolation; stall isolation, appliance fit, compatibility culture) and SwiftUI clients; monorepo; verification defines completion; personal-tool scope; Freeside never rebuilds diff review.

Changed in v2 (decider in parentheses):
1. **No GitHub write credential in any workspace; daemon-side push through a validating policy chokepoint.** (Review 1; accepted as v1's largest flaw.)
2. **"Bounded execution isolation"** replaces "hard isolation"; provider-credential exposure is a named residual risk pending spike D1. (Review 1.)
3. **StageDriver over vendor batch modes replaces ACP for execution; ACP returns in Phase 3 for interaction.** (Review 1; also the cleaner subscription-terms posture.)
4. **Session durability: workflow recovery guaranteed from inputs/artifacts; provider resume best-effort.** (Review 1.)
5. **Capabilities fixed at spawn; no in-session grants; request-and-exit on insufficiency.** (Review 1; strawman vs v1's intent but adopted as costless hardening.)
6. **Control-plane config loads only from approved default-branch commits; workspace copies are data.** (Review 1.)
7. **Workflow in Go; YAML is policy only; DSL deferred until three shapes repeat; typed digest-addressed artifacts; digest-bound approvals.** (Review 1.)
8. **Verifier and janitor are deterministic software; card facts computed by the engine, agent text labeled as claims.** (Review 1.)
9. **SQLite authoritative for workflow state; inbox/outbox with idempotency keys; corrected restart claim.** (Review 1.)
10. **Polling-first GitHub; webhooks later as optimization.** (Review 1; v1's webhook topology was unimplementable as drawn.)
11. **Runner backends are capability classes; no silent downgrade; SwiftUI work exempt from the pipeline until a macOS class exists.** (Review 1.)
12. **Subscription auth is a Phase 0 determination; concurrency leases; API-key mode a supported fallback; usage is observed telemetry; budgets limited to enforceable controls.** (Review 1.)
13. **Cross-provider review demoted to routing hypothesis with a paired-experiment protocol.** (Review 1.)
14. **Attention inbox is part of the control system: AttentionItem domain model with lifecycle and digest binding; minimal three-screen client and push are Phase 1; headless-first sequencing reversed.** (Review 2.)
15. **Elaboration stays in the v1 slice, severable by design; kill criterion excludes elaborator weakness.** (User choice, overriding review 1's deferral; review 2 concurred.)
16. **Discuss = stage re-invocation with a feedback artifact.** (This revision; ACP-less Phase 1 needs defined semantics.)
17. **Convergence controller deferred to Phase 2; Phase 1 ships caps plus mechanical convergence counts.** (This revision, trimming review 2.)
18. **Inbox/outbox and the two death tests are Phase 1; the full injection campaign is Phase 2.** (This revision, splitting the reviews' difference.)
19. **Devlogs split by cadence: repo protocol for human sessions, artifact-store summaries for autonomous runs, shared promotion channel.** (This revision, deviating from review 1's blanket removal, with reasons in Section 8.)
20. **Plan gating by materiality, not per-edit; materiality rules are control-plane policy.** (Review 1, with this revision's trust note.)
21. **API provisional until exercised; persisted schemas versioned; "freeze the boundary" dropped as a Phase prerequisite.** (Review 2.)
22. **Market/moat language removed from technical decisions; metric is personal net leverage.** (Review 1.)


---

## Revision 3 (superseded before commit)


Held from v2: daemon owns workflow state, clients thin; GitHub owns source/review/merge; chat authors artifacts, engine executes artifacts; gates daemon-native; Go daemon and SwiftUI clients; monorepo; verification defines completion; personal scope; capabilities fixed at spawn; control-plane loads from approved default-branch commits; typed digest-bound artifacts and approvals; SQLite authoritative with inbox/outbox; polling-first; runner capability classes without silent downgrade; SwiftUI bootstrap exemption; subscription auth via native vendor tooling with leases and API-key fallback; cross-provider review as routing hypothesis; attention inbox as control system with minimal three-screen client in Phase 1; elaboration in scope, severable (user); discuss as stage re-invocation; devlog cadence split; materiality-gated plans; provisional API; market language excluded.

Changed or added in v3 (decider in parentheses):
1. **Phase 0 deleted; safety questions become 1A implementation gates persisting as tests; baseline logging passive; trials replaced by instrumented real work.** (Review 3; accepted with baseline retention and delegable artifacts folded into 1A week one.)
2. **Decision 17 reversed: the minimal convergence controller and review_diminishing_returns / review_dispute items are Phase 1; yield, not rounds, ends review; crash retries separated from remediation.** (Review 3; accepted as fixing a v2 regression against the validated workflow.)
3. **Finding classifier named as a real 1B component with sampled accuracy telemetry; ceilings retained as guards against label-driven misbehavior.** (This revision; the review hand-waved structured findings into existence.)
4. **ReviewSource abstraction beside StageDriver; CodexGitHubReview first; local reviewer is the Phase 2 hedge.** (Review 3.)
5. **Review triggering is exclusively control-plane: auto-review preferred and digest-audited; framework-issued re-requests otherwise; no submitter-side trigger ever; fail-closed to an attention item.** (User; injection rationale recorded.)
6. **Repository CI/automation trust profiles with digest-bound audits; default audited_same_repo for owned repos; fork/staging profiles for secret-bearing repos; fail-closed publish for unaudited repos; the Mac Studio is never a self-hosted runner for managed repos.** (Review 3; fork-default corrected, runner prohibition added, this revision.)
7. **Hostile import boundary and clean-room verification as explicit subsystems; malicious fixtures permanent; first repo has baked dependencies, provider-only agent egress, no-network verification.** (Review 3.)
8. **Credential modes declared per run: subscription_contained (default, documented residual exposure), api_key_isolated (Phase 2, supported), local_trusted; Claude is the only local driver in Phase 1.** (Review 3; setup-token scope claim demoted to verify-during-1A.)
9. **Control-plane trust extended to vendor auto-loaded instructions; trusted-base overlay in remediation and local-review workspaces; instruction-file diffs always risk-flagged.** (Review 3.)
10. **Effectively-once replaces exactly-once: deterministic identities, run markers, check-before-create, reconciliation after ambiguity.** (Review 3.)
11. **Per-resource state reconciliation replaces the fictional global cursor.** (Review 3.)
12. **Type-specific attention actions; optimistic decision concurrency with version binding; full artifact rendering for spec approval; notifications as read-only hints.** (Review 3.)
13. **Go rationale trimmed to the appliance case; stall-isolation comparison removed.** (Review 3.)
14. **False-ready split into mechanical / substantive / safety, with per-class tolerances.** (Review 3.)
15. **1A and 1B exit criteria separated: 1A proves safety and durability only; the attention thesis attaches to 1B.** (This revision; the 1A slice tests ready_for_final_review before spec_approval exists.)


---

## Revision 4 (committed)


Each revision's material changes are recorded here with deciders. Revision 4 folded in five delta sets: optimization telemetry closure; workflow initiators (restoring autonomous initiation that revision 3 had narrowed unintentionally); a fourth external review (client synchronization and conversations, reviewer instruction poisoning, cross-store durability, trusted verification recipes, plus corrections); three standing user constraints (portability, autonomy preservation, operational simplicity); and the naming stack.

Held from revision 3 (abbreviated): daemon owns workflow state, clients thin; GitHub owns source/review/merge; chat authors artifacts; gates daemon-native; Go + SwiftUI; monorepo; verification defines completion; personal scope; capabilities at spawn; control-plane from approved commits; digest-bound artifacts and approvals; SQLite + inbox/outbox; polling-first; capability-classed runners, no silent downgrade; SwiftUI bootstrap exemption; native vendor tooling with leases and API-key fallback; cross-provider review as routing hypothesis; attention inbox as control system; elaboration in scope, severable (user); devlog cadence split; materiality-gated plans; provisional API; Phase 0 deleted into 1A gates; yield-driven review with separated crash retries; finding classifier named; ReviewSource with CodexGitHubReview; control-plane-only review triggering (user); CI trust profiles, audited_same_repo default, no self-hosted runner; hostile import and clean verification; credential modes; effectively-once; per-resource reconciliation; type-specific version-bound attention actions; mechanical/substantive/safety false-ready; 1A/1B exit split.

New in revision 4 (decider in parentheses):
1. **Client sync and conversation model** (Section 5.14): revision/epoch, snapshots plus invalidations, device pairing, command idempotency, conversation/message/invocation domain, discuss transactions, ten permanent sync tests. (Review 4; cached read-only view with freshness banner added, this revision.)
2. **Reviewer-instruction poisoning closed**: nested instruction paths publish-blocking in the ordinary workflow; control-plane change path required; auto-review is not independent review for PRs modifying its instructions. (Review 4; punctured revision 3's "reads through GitHub" parenthetical.)
3. **Coherent backup invariant**: blob-before-row ordering, restorable-only-with-closure, digest-verified restore, new epoch after rollback; orphan GC respects retention. (Review 4; retention amendment this revision.)
4. **Trusted verification recipes**, with the named residual that candidate test code still executes inside the contained envelope. (Review 4; residual named this revision.)
5. **Corrections batch**: 1A credential-criterion wording; agent_question and publish_blocked actions; capability retries from predefined manifests; preference-to-policy via proposal PR; open-PR-as-navigation with reconciliation-driven resolution; spec revision diff cards; immutable raw findings with annotation-only classification and no-dismissal defaults; intake scanner; 1A CI audit scoped to one reviewed profile plus drift detection; fake driver and review source as permanent fixtures; build order adopted. (Review 4.)
6. **Initiators restored**: manual/label/scan with propose|auto_start, run_proposal items, chaining on the Phase 2/4 horizon; revision 3's narrowing recorded as unintentional drift. (This revision; user prompt.)
7. **Optimization telemetry closed**: relational trace store, timing chains, fault-class capture, defect back-links, shadow-review sampling as the routing comparison's data source. (This revision; user prompt.)
8. **Portability as principle**: Linux a supported class, no Apple-only daemon dependencies, Linux CI from day one, cloud exposure documented. (User.)
9. **Autonomy preservation as principle**: interruption budget with planned/exceptional tagging, exceptional rate as tracked health metric, self-service rule, rein posture as maturity dial. (User.)
10. **Operational simplicity as principle with committed targets**: setup/onboard/doctor, manifest-flow App creation, permissive first-run defaults with honest class reporting. (User.)
11. **Naming stack**: Freeside; category "an agent control plane"; register "the harness runs the agent; the reins are yours"; subsystems envelope, signet, gauntlet; `rein:` as the gate-posture policy key. (User.)


---

## Revision 5 (superseded before commit)


Each revision's material changes are recorded here with deciders. Revision 5 folded in the fifth external review (synchronization semantics, invocation idempotency, checkpointed backups, out-of-process gauntlet, non-waivable gates, operating modes, Linux reclassification, sequencing) and the implementation-coordination model developed in discussion.

Held from revision 4 (abbreviated): daemon owns workflow state, clients thin; GitHub owns source/review/merge; chat authors artifacts; gates daemon-native; Go + SwiftUI; monorepo; verification defines completion; personal scope; capabilities at spawn; control-plane from approved commits; digest-bound artifacts and approvals; SQLite + inbox/outbox; polling-first; capability-classed runners, no silent downgrade; SwiftUI bootstrap exemption; native vendor tooling with leases and API-key fallback; cross-provider review as routing hypothesis; attention inbox as control system; elaboration in scope, severable (user); devlog cadence split; materiality-gated plans; provisional API; yield-driven review; finding classifier named; ReviewSource with CodexGitHubReview; control-plane-only review triggering (user); CI trust profiles, audited_same_repo default, no self-hosted runner; hostile import and clean verification; credential modes; effectively-once; per-resource reconciliation; type-specific version-bound attention actions; false-ready taxonomy; 1A/1B exit split; client sync and conversations; reviewer-instruction poisoning closed; trusted recipes; initiators; optimization telemetry; portability, autonomy, and simplicity principles (user); naming stack (user).

New in revision 5 (decider in parentheses):
1. **Cache semantics corrected**: atomic bootstrap snapshots; full-cache revision distinguished from per-entity as_of_revision; revision heartbeat; two new sync tests. (Review 5.)
2. **Conversation sync is whole-snapshot in Phase 1**, curing the append-only violation of mutable statuses under ?after= reads; event-sourced conversations deferred. (Review 5.)
3. **AttentionDelivery per device/channel/attempt; item timing fields become derived aggregates.** (Review 5.)
4. **AttentionItems bind to a generic subject** (run | proposal_batch | project | system); run_proposal gains proposal_batch_id with per-candidate decisions. (Review 5.)
5. **Deterministic invocation IDs into StageDriver and ReviewSource with inspect-based reconciliation; the guarantee is one committed intent and at most one accepted result, never advancing twice.** (Review 5; "exactly one invocation" was unenforceable.)
6. **Checkpointed backups** (SQLite snapshot digest + artifact manifest digest + completion marker) as authoritative restore units, Litestream as low-RPO fill; SQLite pragmas fixed (WAL, synchronous=FULL, foreign_keys, busy_timeout). (Review 5.)
7. **The gauntlet runs out of process, unprivileged**; 1A export is one normalized change manifest, regular files only, daemon-authored clean commits; agent commit history not preserved. (Review 5.)
8. **Shadow-review safety override**: credible critical/high shadow findings block ready status; contamination accepted; disregard added to the safety-failure list. (Review 5; credibility operationalized this revision.)
9. **Non-waivable gate classes; the self-service rule and interruption-budget rule scoped to eligible classes; rein is a preset resolving into digested per-run policy, never a security dial.** (Review 5.)
10. **attended_dev vs unattended operating modes**, resolving the first-run permissiveness / fail-closed contradiction; full conformance at startup, config change, and doctor schedule; lightweight probe per unattended job. (Review 5.)
11. **Linux reclassified as a portability target** until one named deployment matrix passes; `linux_vm` named in the capability model with implementation deferred. (Review 5.)
12. **Setup/onboard/doctor built after the first real 1A run, retained as 1A exit criteria; build order resequenced accordingly; 1A described honestly as large but ordered.** (Review 5.)
13. **Fault-class capture is suggested with one-tap correction and unknown; system_health item type added; mark_seen/dismiss replace acknowledge; device credentials stored as hash/public key with a local pairing ceremony; agent-completion sequence corrected to blobs-then-transaction.** (Review 5.)
14. **Factual tightenings recorded**: nested AGENTS.md reviewer guidance is documented behavior; auto-re-review of remediation heads remains a 1B integration test; the Claude setup token's inference-only scope is documented and contract-tested against the pinned CLI; App-manifest key exchange lands directly in protected storage. (Review 5.)
15. **Implementation coordination model**: wave 0 serial hub, capability lanes with the spine role, contracts-and-fakes as the coordination mechanism, review-bandwidth-bounded width, issue protocol in AGENTS.md, 1A backlog as elaborator fixtures. (This revision; from implementation discussion with user.)


---

## Revision 6 (superseded before commit)


Each revision's material changes are recorded here with deciders. Revision 6 resolved the adversarial self-review findings and added the evidence pipeline.

Held from revision 5 (abbreviated): daemon owns workflow state, clients thin; GitHub owns source/review/merge; chat authors artifacts; gates daemon-native; Go + SwiftUI; monorepo; verification defines completion; personal scope; capabilities at spawn; control-plane from approved commits; digest-bound artifacts and approvals; SQLite + inbox/outbox; polling-first; capability-classed runners; SwiftUI bootstrap exemption; native vendor tooling, leases, API-key fallback; attention inbox as control system with sync/conversation model; elaboration in scope, severable (user); yield-driven review; ReviewSource with CodexGitHubReview; control-plane-only review triggering (user); CI trust profiles; out-of-process gauntlet with normalized manifest; credential modes; effectively-once with invocation IDs; checkpointed backups; non-waivable gates; attended_dev/unattended; Linux as portability target; resequenced build order; coordination model (waves, lanes, spine); naming stack (user); portability, autonomy, simplicity principles (user).

New in revision 6 (decider in parentheses):
1. **Per-stage egress profiles restored** (provider_only, provider_web_read; credential mode as floor; clean rooms stronger than any profile), curing the elaborator/subscription_contained contradiction. (Adversarial self-review F1.)
2. **1B shadow-review arm is a Claude-driver review stage**, supplying the comparison arm and dry-running the local-reviewer hedge. (F2.)
3. **Export helper boundary specified**: never in the live agent VM; workspace mounted read-only in a fresh credential-free context. (F3.)
4. **Preset precedence defined**: explicit keys override rein presets with per-key provenance recorded in resolved policy; example config corrected to show a deliberate, recorded override. (F4.)
5. **1A entry mechanism defined**: `freesided submit` registers a hand-approved spec as a digest-addressed artifact and creates the run. (F5.)
6. **Build-order step 6 clarified**: real items run under manually configured unattended preconditions; step 7 packages those checks. (F6.)
7. **Budget scoping defined**: unprefixed budgets bind per stage attempt; run_-prefixed bind the run; max_diff_files is cumulative versus base. (F7.)
8. **Per-wave fresh-context adversarial review added to wave exits**, mitigating reviewer monoculture. (Meta-finding, this revision.)
9. **Evidence and image pipeline (5.15)**: verifier-owned before/after capture in clean rooms; evidence channel separated from the repo-change manifest; images as opaque blobs (no server-side decoding); EvidencePublisher under effectively-once discipline with the PR Screenshots obligation; OCR scanning recorded as a deferral. (User prompt; this revision.)
10. **Nits closed**: pairing code printable to terminal (no display assumed); digest-idempotent attachment upload endpoint named; macOS CI kept lean for minute billing; Section 10 targets verified against a clean VM or spare machine. (Adversarial self-review.)


---

## Revision 7


Revision 7 folded in the sixth external review as adjudicated.

Held from revision 6 (abbreviated): daemon owns workflow state, clients thin; GitHub owns source/review/merge; gates daemon-native; Go + SwiftUI; monorepo; verification defines completion; capabilities at spawn; control-plane from approved commits; digest-bound approvals; SQLite + inbox/outbox; polling-first; capability-classed runners; SwiftUI bootstrap exemption; native vendor tooling; attention inbox as control system with the full sync/conversation model; elaboration in scope, severable (user); yield-driven review; CodexGitHubReview; control-plane-only review triggering (user); CI trust profiles; out-of-process gauntlet, normalized manifest, export-helper boundary; credential modes; effectively-once with invocation IDs; checkpointed backups; non-waivable gates; attended_dev/unattended; Linux as portability target; per-stage egress profiles; evidence pipeline; per-wave adversarial reviews; coordination model; naming stack (user).

New in revision 7 (decider in parentheses):
1. **Candidate-automation policy**: automation-control paths publish-blocking in the ordinary workflow; trust profiles attest effective PR-job authority (implicit token, OIDC, environments, reusable/composite actions, artifact-consuming privileged jobs); new safety-failure entries. (Review 6.)
2. **Post-agent workspace handoff is a named capability set and the first ward implementation gate**, proven against the actual runtime; the same-VM fallback is a declared weaker class, never described as fresh-context. (Review 6.)
3. **provider_web_read reclassified as a materially wider credential-exfiltration mode**; the 1B elaborator default is **daemon-fetched, digest-addressed research artifacts** via typed fetch requests, chosen from the review's options for security plus provenance and reproducibility. (Review 6; option selection this revision.)
4. **Secret-scanning language corrected to best-effort supported-format scanning** with provenance and publication controls for opaque artifacts. (Review 6.)
5. **Auth-store mutation leases separated from inference concurrency**; max_parallel_executions established experimentally in 1B and exposed to scheduling. (Review 6.)
6. **Three budget clocks**: active-compute budgets, elapsed deadlines, and waiting thresholds raising consolidated blocked items; review ceilings count active time. (Review 6.)
7. **Artifact provenance with trusted publish_eligible**; evidence_snapshot restricted to verifier/daemon artifacts under approved recipes; head-binding invalidation; agent opaque files never auto-uploaded. (Review 6.)
8. **EvidencePublisher deferred to 1B**; schema, provenance enforcement, and client rendering remain 1A. (Review 6.)
9. **Backup confidentiality policy**: encrypted checkpoints, keys outside agent environments, credential exclusion with recovery-may-reauth, per-class retention, doctor checks; required before unattended remote replication of private repos. (Review 6.)
10. **Four pairing/revocation tests added; suite is sixteen.** (Review 6.)
11. **system_health is condition-driven** (acknowledge means seen); **start-with-changes is versioned through a revised proposal artifact**; **notification statuses are submitted/channel-accepted/opened**, never claimed delivery; **client caches protected, with revocation-versus-deletion stated honestly**; **setup elevation is a narrow helper and the daemon never retains root**. (Review 6.)
12. **1A formalized into internal exits 1A.0/1A.1/1A.2**, with the handoff gate investigated early but blocking only 1A.2. (Review 6.)
13. **The first repository is deliberately boring, not Freeside**; Freeside becomes the bootstrap test after the path works. (Review 6; reverses this conversation's earlier self-hosting instinct.)
14. **The classifier is never sole gatekeeper of the shadow safety override**: raw critical/high claims get a second adjudication or an attention item regardless of classifier confidence. (This revision, sharpening review 6.)
15. **Naming amendment: the runner subsystem is the ward** (formerly envelope, which broke register with signet/gauntlet/daemon and greps poorly against message/HTTP-envelope vocabulary); the generative naming rule is restated as the binding-and-summoning register with mundane surface readings, replacing the riding-tack line, which no longer described practice. The flight-envelope concept survives as explanatory prose only. (User.)

---

## Revision 8

Revision 8 records the development record-keeping migration; the product spec is unchanged.

Held from revision 7 (abbreviated): every held and new revision-7 item, unchanged, except the devlog cadence split with its shared promotion channel, which this revision replaces.

New in revision 8 (decider in parentheses):
1. **Selective decision notes replace the devlog cadence split and shared promotion channel**: a note is mandatory only for the change classes AGENTS.md's High-assurance list names; the issue tracker and git carry all active work state; historical entries are frozen evidence. (User.)


---

## Revision 9

Revision 9 records the accelerated open-source publication decision; the
product architecture and phase deliverables are unchanged.

Held from revision 8 (abbreviated): every product decision held through
revision 7 plus revision 8's selective decision-note protocol, unchanged.

New in revision 9 (decider in parentheses):
1. **Open-source publication moves from Phase 4 to Phase 1A under AGPL-3.0-or-later, including owned prior revisions**: the network-service architecture still supports the original AGPL candidate; exhausted private-repository Actions capacity changes the timing, not the product roadmap or support commitments. Repository visibility changes only after the license and historical grant land. (User; ADR 0001.)

---

## Revision 10

Revision 10 codifies the brand register; product architecture and phase
deliverables are unchanged.

Held from revision 9 (abbreviated): every product decision held through
revision 8 plus revision 9's accelerated open-source publication, unchanged.

New in revision 10 (decider in parentheses):
1. **The brand register is codified as identity policy**: the tagline evolves to "the harness runs the agent; you hold the reins" (control as a held state, not a transfer); Freeside is fixed as a proper noun outside URL/daemon contexts; the two-ground visual register (light = Freeside, dark = Straylight), the signet-box mark, and the accent grammar (bronze/tawny as one metal in two ages; green reserved for the semantic palette) are adopted. Rationale and the complete rejected-alternatives record live in the brand decision note. (User; devlog 2026-07-17-0050-brand-register.md.)

---

## Revision 11

Revision 11 makes the networkless exporter boundary a named runner/policy
contract.

Held from revision 10 (abbreviated): every product decision held through
revision 9 plus revision 10's brand register, unchanged.

New in revision 11 (decider in parentheses):
1. **A networkless-export capability becomes binding**: add
   `supports_networkless_export` to §5.7 so unattended policy can require the
   exporter egress boundary without naming Apple container's mechanism. The
   ward implementation and live runtime proof remain #78's responsibility.
   (User; #78.)

---

## Revision 12

Revision 12 records the workspace-handoff outcomes: the declared strong class
and the network-free exporter precondition for unattended mode.

Held from revision 11 (abbreviated): every product decision held through
revision 10 plus revision 11's networkless-export capability, unchanged,
except revision 7's clause declaring the same-VM fallback a weaker class,
which decision 1 below refutes and supersedes.

New in revision 12 (decider in parentheses):
1. **The strong handoff class is declared**: §5.7 names
   `fresh_vm_read_only_volume_handoff` for Apple container 1.1.0, conditional
   on the conformance checks, and records the same-VM fallback as refuted by
   execution on this runtime (no host hot-detach; a guest unmount is not a
   credential-device detach), never to be implemented or declared. This
   supersedes revision 7's clause that named the fallback a declared weaker
   class. (User;
   docs/spikes/workspace-handoff.md, devlog
   2026-07-14-2113-wave1-planning.md; #79.)
2. **The network-free exporter becomes an explicit unattended precondition**:
   the `unattended` mode row names the proven `supports_networkless_export`
   boundary, closing the spike's open exporter-network boundary at the policy
   level. (User; #78, #79.)

---

## Revision 13

Revision 13 specifies comprehension: §9 grows from two lines into a normative
presentation specification.

Held from revision 12: every product decision, unchanged. §9's original
"present evidence packets first" is reinterpreted rather than dropped: the
short labeled summary now leads above the evidence packet, and evidence
precedes long-form agent text.

New in revision 13 (decider in parentheses):
1. **Comprehension is specified as a first-class attention concern**: a
   four-layer card ordering (ask and daemon facts, labeled summary, evidence
   packet, drill-down), three required digests (change summaries, plan
   altitude, digested review feedback), per-item-type leads for all ten
   Phase 1 types, summary provenance (deterministic card facts from the
   daemon under §12's mechanical false-ready; judgment summaries as labeled
   claims from the stage agent, never in `evidence_snapshot`, with promotion
   to an independent briefer on recurring audited summary-evidence
   contradictions), and comprehension metrics paired against correctness.
   Rejected alternatives (daemon-templated, verifier-produced, and
   independent-summarizer-now provenance) live in the decision note. (User;
   PR #192 review, devlog 2026-07-20-1137-comprehension-spec.md; #194.)

---

## Revision 14

Revision 14 adopts the agent-proposed commit plan through the gauntlet:
commit structure crosses as grouping, ordering, and messages over the final
validated change set, and the daemon re-authors one clean commit per
resolved non-empty plan group.

Held from revision 13: every product decision, unchanged. §5.6's
clean-commit framing is narrowed, not dropped: the daemon still authors
every commit, one per resolved non-empty plan group instead of exactly one,
and the
single commit remains the default and the fallback. Revision 5 decision 7's
"agent commit history not preserved" clause is upheld and clarified: the
agent's real history, as git state, still never crosses; what the candidate
branch gains is agent-proposed structure over validated content.

New in revision 14 (decider in parentheses):
1. **Agent commit structure crosses the gauntlet as a proposed commit
   plan**: the agent writes a plan (ordered groups of changed paths plus
   messages) as ordinary data at a reserved workspace path; the daemon
   derives the authoritative base-to-final change set, verifies exact
   cover and structural validity of each constructed tree, and screens
   each resolved non-empty group's publishing message under the
   digest-bound §5.5 `commit_plan` mode and built-in `message_ruleset`,
   then re-authors one clean commit per resolved non-empty group; the ward's
   whole-output handoff verification covers the plan like every exported byte.
   Tree content is confined to the trusted base and validated snapshot by
   construction; screened publishing-message text is the separate new
   published surface.
   V1 ships `single_commit` (conservative default) and `plan_preferred`
   (on a non-empty import, an absent plan or an enumerated agent-caused
   structural or non-secret screening rejection falls back to one commit
   with a surfaced notice; under `plan_preferred`, zero-change imports use the
   empty-commit path after the tolerant scan and surface a present plan as not
   honored; a
   trusted-base collision at the reserved path or any descendant blocks both
   modes; under `plan_preferred`, a decoded secret anywhere in the plan's text
   stays publish-blocking per §3.1; other failure classes remain blocking);
   `plan_required`, ruleset extensions, and a run-scoped plan
   drop are deferred by decision until real usage demands them.
   The serialized-history design worked to near-completion on PR #213
   (closed as superseded) was rejected: reading hostile `.git` put a
   parser inside trusted compute whose hardening bought availability but
   no provenance, and the isolated-generator variant kept the widened
   publication surface (intermediate-only content publishing forever).
   Rejected alternatives and the full design live in the decision note.
   (User; PR #192 review, devlog
   2026-07-20-1145-gauntlet-commit-structure.md; #193.)

---

## Revision 15

Revision 15 harvests the intro review (PR #192, issue #208) into the
charter: the thesis grants agents autonomy, the objective is a positive
return, the success claims become necessary gates with an explicit
numerator, the auto-merge door stays deliberately open, oversight and
standing-grant promotion become stated principles, durability names its
cannot-safely-retry fallback, and routing inputs and manual-balancing
accounting are stated.

Held from revision 14: every decision not named below, unchanged. The §1
identity (local, durable workflow controller; agent control plane; one
owner) is unchanged; the thesis rewording changes emphasis, not scope or
authority. Non-goal 1's IDE/review-surface exclusion is narrowed in wording,
not substance: Freeside still never rebuilds review, and merging stays on
GitHub; what changes below is that the auto-merge absolute becomes an
explicitly open question.

New in revision 15 (decider in parentheses):

1. **The canonical thesis grants autonomy.** §1, README, and AGENTS.md now
   read "grants agents the autonomy to turn work items into evidence-backed
   pull requests", superseding "turns a software work item into an
   evidence-backed pull request". (User; devlog
   2026-07-20-2331-plan-alignment-harvest.md; #192, #208.)
2. **The objective is a positive return, and the success claims are
   necessary gates.** §1's measure is restated as useful, correct work worth
   more than the attention, maintenance, money, and risk it costs; claim 1
   gains its numerator (work per unit of attention rising against a
   passively logged, normalized baseline); claim 3 is verified by
   conformance and adversarial tests, never read off telemetry; passing all
   four is named necessary, not sufficient. §9 Measurement adds
   normalization by volume and risk and maintenance accounting; the §11
   exit criterion and §12 kill criterion align to the same per-unit
   measure, and §4/§8 subordinate open-to-decision time to it as the
   headline attention-latency metric. (User; devlog
   2026-07-20-2331-plan-alignment-harvest.md; #208.)
3. **The auto-merge door stays deliberately open.** §2 non-goal 1 drops
   "never auto-merges": code review and merging stay on GitHub, human merge
   is the current accountability checkpoint, and whether narrow,
   risk-bounded classes of change ever earn automatic merge remains an open
   question, adopting the owner decision recorded on PR #192. (User; devlog
   2026-07-20-2331-plan-alignment-harvest.md; #192, #208.)
4. **Oversight and standing-grant promotion become stated principles.** New
   §3.5 states oversight as non-optional and deliberately frictionless;
   §3.1 gains the promotion criteria: low risk, stable preconditions, and
   bounded downside, never repetition alone. (User; devlog
   2026-07-20-2331-plan-alignment-harvest.md; #208.)
5. **Durability names its fallback.** §5.9: anything that cannot be safely
   retried waits for me. (User; devlog
   2026-07-20-2331-plan-alignment-harvest.md; #208.)
6. **Routing inputs are named and manual balancing is accounted.** §8
   states routing policy is informed by task class, quality, latency,
   usage, and cost, and counts today's manual provider balancing in the
   attention accounting; §2 non-goal 5's deferrals open on recorded
   outcomes. The intro's "stops opening pull requests" drift claim was
   verified against §5.5 and needed no edit. (User; devlog
   2026-07-20-2331-plan-alignment-harvest.md; #208.)

---

## Revision 16

Revision 16 establishes the multi-account GitHub App identity model: every
operator is a distinct agent principal, while registration topology is an
owner policy choice between one public personal-account App by default and
private per-owning-account Apps as the work-account opt-in.

Held from revision 15: every decision, unchanged. Personal-tool scope still
means one owner per Freeside deployment; this revision specifies how separate
operators remain separate principals and how one operator acts across several
repository-owning accounts and machines.

New in revision 16 (decider in parentheses):

1. **GitHub publication identity is a per-user principal with
   owner-selected registration topology.** The default is one public,
   personal-account-owned App per operator, installed per repository-owning
   account through GitHub's native approval and repository-selection flow;
   the opt-in work-account posture uses one private App per owning account
   when the organization must own and terminate the credential. Both
   postures bind trust to numeric App IDs, onboarded repositories, known
   registrations and installations, and trusted principals. Both postures
   additionally require an always-on installation-grant janitor
   that suspends any installation with unrecorded repository grants; public
   registrations also delete untrusted-owner installations. Unsolicited
   authority neither authorizes Freeside minting nor reaches AttentionItems.
   Each worker-bound installation-token request names exactly one canonical
   repository ID and the approved permissions, and Freeside verifies the
   returned repository, permissions, and expiry before exposing the token. A
   daemon-internal, read-only, immediately revoked janitor credential is the
   only full-installation enumeration path, is gated before mint to a trusted
   installation or metadata-matched pending envelope, verifies pending
   repository IDs only after enumeration, and is never worker-exposed. A
   bounded pending-install-or-expansion intent with no new authority serializes
   native installation and repository-selection changes with the janitor. The
   binding set, pending intent, and expiring mutation lease are principal-wide
   CAS state; competing daemons attach or wait, and multi-machine installation
   mutation fails closed without that shared authority. Both
   pending and trusted installations require selected-repository mode before
   exact ID comparison. Callback, polling, or explicit local resume can make an
   exact pending match reviewable; only the accepted local trust review promotes
   it. Its expected owner and exact repository delta are a temporary
   reconciliation exception but gain no authority. Grant drift enters terminal
   quarantine and requires deletion plus fresh
   installation; Freeside never auto-unsuspends the drifted installation.
   Keys are per-machine, individually revocable, and tracked by GitHub's
   displayed SHA-256 fingerprint; names are canonicalized
   from the manifest conversion response, same-principal multi-daemon
   concurrency is expected, and bot-user-ID-bearing `Co-authored-by` trailers
   add human-readable provenance without replacing App-ID credential checks.
   Native GitHub installation and organization approval are an explicit
   account-onboarding prerequisite; Phase 1A's one-step repository target
   begins after that prerequisite completes.
   Rejected alternatives, residuals, and revisit conditions live in the
   decision note.
   (User; devlog 2026-07-22-2124-multi-account-agent-identity.md; #244, #251.)

---

## Revision 17

Revision 17 replaces same-principal concurrent daemons and their unhosted
shared CAS ledger with an active/passive movable control plane. It preserves
per-machine GitHub App credentials while making cross-machine continuity a
durability and takeover contract.

Held from revision 16: every decision except the same-principal concurrent
writer requirement and its principal-wide installation-mutation ledger. The
identity, mint, onboarding, and janitor protections otherwise remain intact.

New in revision 17 (decider in parentheses):

1. **The control plane is movable, not concurrent.** A stable
   `control_plane_id` spans enrolled hosts, but exactly one host owns the
   global execution seat. `standalone` remains the zero-configuration,
   single-machine contract. `portable` adds a remote durability frontier and
   active-epoch compare-and-swap only after a complete activation ceremony.
   Every portable external effect requires the current epoch and a remotely
   durable intent; store unavailability therefore stops effects. Complete
   encrypted checkpoints, an encrypted append-only journal, encrypted
   content-addressed blobs, and one atomic remote head make acknowledged
   conversations, decisions, workflow state, and artifacts recoverable on
   another enrolled host. Graceful and crash takeover restore the whole
   frontier and record explicit adoption; graceful handoff quiesces workspace
   writers before capturing the normalized workspace, while crash recovery
   returns to the last successful daemon-side push and may lose all unexported
   in-flight changes. Store eligibility is capability- and conformance-based,
   with direct R2 as the first reference backend and consumer sync folders
   excluded. Host-specific data-key wraps plus an offline recovery wrap close
   the recovery path; excluding a host first revokes and verifies denial of its
   replica credential, then rotates the data key and wraps. Per-machine GitHub
   App keys remain independently revocable. The single active writer replaces
   principal-wide installation leases and binding-set versions; pending
   envelopes bind to `active_epoch` and `durable_intent_revision`.
   Rejected alternatives and revisit conditions live in the decision note.
   (User; devlog 2026-07-23-1932-movable-control-plane.md; #264.)

## Revision 18

Revision 18 scopes the §5.7 unattended backup-health gate for Phase 1A.2 so
the first real unattended runs do not wait on the encrypted checkpoint,
replacing a prose "supervised" posture with an enforceable admission
predicate.

Held from revision 17: every decision.

New in revision 18 (decider in parentheses):

1. **The 1A.2 backup-health exception is a mechanical waiver, not prose.**
   Unattended admission may waive only the encryption-state dimension of
   backup health, with checkpoint currency, artifact closure, and
   restore-test age still gating admission against the local owner-only
   checkpoint (§5.10), only while an explicit operator-set
   `backup_encryption_waiver` naming the exact trusted numeric repository ID
   it covers is configured, the run targets exactly that repository, and the
   build does not yet carry the encrypted,
   digest-bound `BackupCheckpoint`; a build that carries it rejects the
   waiver as invalid configuration, retiring the exception. Each waived
   admission is recorded in the run's audit record and surfaced as a
   `system_health` item the validated waiver configuration supersedes per
   §4, visible but not blocking. The encrypted checkpoint must land before
   the Phase 1A exit; the doctor packages its encryption check. Keeps a
   serialized contract unit off the first real runs' critical path.
   Rejected alternatives and revisit conditions live in the decision note.
   (User; devlog 2026-07-26-0957-1a2-chain-repair.md; #305.)

## Revision 19

Revision 19 makes the measured golden-image shape canonical, repairs the
project-image dependency order exposed by removing the checked-in stand-in, and
aligns the first-repository criteria with the selected target.

Held from revision 18: every decision.

New in revision 19 (decider in parentheses):

1. **Golden agent and project images share one ward-enforced realized shape.**
   Image metadata may not alter that shape; project images bake the exact
   repository dependency closure and trusted recipe configuration, prove that
   recipe verbatim without network, and reach ward only through
   registry-resolvable digest references. A build-time tag is a measured Apple
   `container` 1.1.0 compatibility hop whose exact base digest is verified and
   recorded, not execution authority.
2. **The reusable project-image builder precedes and survives onboarding
   packaging.** It is manually proven before #237's real runs, then #238 invokes
   the same primitive. A checked-in image for one repository would import
   another project's dependency churn; a second onboarding implementation
   would let the proof and packaged behavior diverge.
3. **The first repository is selected by behavior, not language.**
   `freeasinbird/gh-imgup` remains the selected target because its authority is
   representable, its trusted recipe can run offline, and it has ordinary work
   for the gauntlet. The prior Go and `go test`/`go vet` wording was a stale
   example, not an eligibility rule.
   Rejected alternatives and revisit conditions live in the decision note.
   (User; devlog 2026-07-26-2330-phase1a-image-order.md; #325, #337.)

---

## Revision 20

Revision 20 makes the operator stop of unattended operation a durable,
command-bound transition with an explicit resume action, and defines the §4
blocking/supersession semantic as durable typed state consulted in the
admitting transaction (#319, #321).

1. **Stopping unattended operation is a durable transition with an explicit
   resume.** Accepting `stop_unattended` on a `system_health` item appends a
   durable, command-bound operating transition and raises a notice offering
   the new `resume_unattended` action — the only writer of the resumed state,
   so a restart alone never resumes. The §4 blocking/supersession rule is
   durable typed state on the item, re-validated against live configuration
   at every unattended admission, and the whole operating-state gate is one
   shared predicate consulted in the admitting transaction and before any
   dispatch whose operating mode is unknowable.
   Rejected alternatives and revisit conditions live in the decision note.
   (User; devlog 2026-07-27-1846-durable-stop-and-supersession.md; #319,
   #321.)

---

## Revision 21

Revision 21 admits one operator-host instruction file as a snapshot-at-admission
control-plane source while preserving the rule that no agent-writable surface
feeds behavioral authority (#375).

Held from revision 20: every decision.

New in revision 21 (decider in parentheses):

1. **Vendor instructions mirror the operator host through an immutable
   per-run snapshot.** Admission dereferences the configured vendor instruction
   path once, records exact bytes or explicit absence, binds present content by
   digest separately from the stage prompt, and closes it under backup. Ward
   injects only that materialized file through a read-only vendor-native
   overlay; it never mounts the live host directory or inherits neighboring
   configuration. Repository auto-loaded instructions remain trusted-base
   content, and the launch contract reapplies that source at startup, recovery,
   resume, and child invocation. The host file intentionally has no repository
   approval gate or history: the operator already controls it, and each run's
   immutable digest makes drift observable and replay-stable. Rejected
   alternatives and revisit conditions live in the decision note.
   (User; devlog 2026-07-28-1908-host-vendor-instructions.md; #375.)

---

## Revision 22

Revision 22 resolves the Claude credential-delivery and writer-outcome
topology after the production driver's gate failure (#380), replacing the
refuted credential-store and instruction-mount hypotheses with a
launcher-mediated contract proved by execution on the pinned image.

Held from revision 21: every decision, with one realization amended: the
pinned CLI co-locates user instructions with writable session state, so
revision 21's read-only vendor-native overlay becomes a read-only explicit
instruction bundle under `--safe-mode`, separate from the narrow writable
resume and shell-initialization subtrees; the admitted digest remains the
trust anchor.

New in revision 22 (decider in parentheses):

1. **The Claude setup token is launcher-delivered, never spec-borne.** A
   per-identity read-only token volume is the only identity-persistent mount;
   no per-identity writable Claude state enters execution. The launcher argv
   reads the token into the CLI process environment at exec, the writer's
   spec environment is empty, and the value never enters argv text, inspect
   reports, ward journals, or driver state. Process-tree ambience is the
   documented `subscription_contained` residual.
   (User; devlog 2026-07-29-1750-claude-credential-topology.md; #380.)
2. **Writer outcome authority is a gate-authored nonce marker with a
   journalled crash bridge.** `ExecutionOutcome` is canonical for failed,
   canceled, and lost invocations; `ExecutionExport` is canonical for
   completion. Before cleanup can erase marker or workspace evidence, ward
   durably records cancellation intent or a validated nonzero status, then
   closes canceled or failed only after required capture and teardown. A
   live daemon sets `WriterComplete` only after stopped or absent, matching
   nonce, zero status, and proxy-health-throughout all hold. Recovery never
   synthesizes that bit. Cancellation intent outranks a durable failure
   status, which in turn outranks marker state; marker classification runs
   only when neither amendment exists. Missing, malformed, or mismatched
   evidence, and zero without an already-durable completion bit, fail closed
   as lost after absence proof and teardown. A
   canceled invocation remains terminal; continuation starts a new attempt
   from the restored workspace as untrusted input.
   (User; devlog 2026-07-29-1750-claude-credential-topology.md; #380.)
3. **Phase 1A isolates executable Claude configuration while retaining exact
   provider resume.** Every gate-mediated launch gets a verified read-only
   config root, fresh `session-env` scratch, `--safe-mode`, and a read-only
   explicit bundle composed from admitted host and trusted-base repository
   instructions. Only the invocation's `projects/` continuity volume crosses
   launches. Startup and forked resume use daemon-generated, pre-journalled
   exact session IDs; resume proves predecessor absence and retains the
   credential lease and fence. Recovery adopts or reaps the exact existing
   launch and never duplicates it. `InvocationChild` remains unavailable; a
   CLI process the agent itself spawns is untrusted agent activity.
   (User; devlog 2026-07-29-1750-claude-credential-topology.md; #380.)

---

## Revision 23

Revision 23 reschedules the local Codex execution driver from Phase 2 "if
useful" to committed 1B work, on the #395 feasibility spike's go verdict:
single-provider execution capacity is a demonstrated availability risk, not
a Phase-2 hypothesis.

Held from revision 22: every decision except the two this revision
overturns: revision 3's "Claude is the only local driver in Phase 1"
(item 8) and the Phase-2 optional placement of the Codex driver.

New in revision 23 (decider in parentheses):

1. **The Codex execution driver is scheduled 1B work, an execution capacity
   hedge.** Changed assumption: its Phase-2 "if useful" placement rested on
   Claude execution capacity being sufficient, and operator experience shows
   usage limits stall real work, so availability, not provider comparison,
   motivates the driver; the shadow-review experiment cannot answer a
   capacity problem. Overturns "Claude is the only local driver in Phase 1"
   (revision 3) and the Phase-2 placement. Grounded in the #395 spike's go
   verdict; adoption stays blocked on the #401 pre-adoption gates. The build
   chain (the `agent-codex` base and its derived project images, ward's
   second vendor topology, the driver binding, the selection contract)
   lands as follow-on 1B units after the 1A.2 exit. Single-provider execution capacity joins the Section 14 risk
   register. Unchanged: no automatic provider fallback (non-goal 5), and
   shadow findings stay recorded, never routed (Section 7).
   (User; devlog 2026-07-30-1942-codex-capacity-hedge.md; #396.)

---

## Revision 24

Revision 24 completes the real production publication path's visible Git
identity and failure-containment contracts after the first authorized live
proof exposed both as material gaps.

Held from revision 23: every decision except revision 16's
bot-user-ID-bearing `Co-authored-by` attribution choice, which this revision
replaces. The numeric GitHub App authority model from revision 16 remains
unchanged.

New in revision 24 (decider in parentheses):

1. **Daemon-authored commits use the selected App bot as primary author and
   committer.** GitHub therefore associates the commit with the same visible
   App principal and avatar that publishes it. Freeside resolves the canonical
   bot account and durably binds each run's attribution to the registration
   selected by the repository-scoped installation token before execution or
   import. The slug and bot user ID remain attribution metadata; numeric App
   ID, installation, repository, and token-mint checks remain authority.
   (User; devlog 2026-07-31-0907-complete-production-pipeline.md; #411.)
2. **Production-publication errors are contained per durable task.**
   Environmental and mutable-authority failures retain the immutable task and
   retry with bounded pacing; permanent external refusals create a durable
   repair hold; malformed durable reconstruction and other state
   contradictions remain fail-loud. A successful durable outcome survives a
   later lock-release failure. This replaces per-call-site fatal propagation,
   which let one external failure terminate the daemon and could only converge
   by enumerating an open-ended error surface.
   (User; devlog 2026-07-31-0907-complete-production-pipeline.md; #411.)

---

## Revision 25

Revision 25 lands the "World model, proposals, and judgment calls" revision
(#420) with #427's review-stage change folded in at the owner's 2026-07-31
reopen: daemon judgment calls with per-site authority contracts, the closed
proposed-effect registry, human-gated follow-up issue filing, the durable
scheduler, post-merge recompute and the frontier projection, the
verification state algebra, the 1B restructure into internal exits
1B.0/1B.1/1B.2 with UI surfaces, provisional contracts for deferred
subsystems, and review as a durable Freeside-invoked, Freeside-orchestrated
workflow stage.

Held from revision 24: everything except the three statements this revision
overturns — Section 4's GitHub-Projects-as-passive-all-work-view, Section
11's Phase 3 initiative-view placement, and Section 5.3's "one primary
review source, CodexGitHubReview" (with the 1B chain's
control-plane-triggered Codex review step reshaped).

New in revision 25 (decider in parentheses):

1. **Daemon judgment calls are contract-bound** (Section 5.13): terminal
   authority modes annotate / propose / explain / choose are exhaustive;
   every call site carries exactly one per-site authority contract; advisory
   output lives in a store structurally unreachable by policy evaluation;
   daemon-side inference is its own contract, never a reuse of
   `provider_only`. The control plane stays operable and fail-safe with
   inference down.
   (User; devlog 2026-07-31-1830-world-model-plan-revision.md; #420.)
2. **Agent-requested real-world effects exist only as proposals into a
   closed effect registry** (Section 5.13): fixed Go types, trusted
   constructors, gates; daemon-generated proposal-instance IDs under stable
   admission idempotency keys are the effect identity; semantic content
   never defines occurrence identity. Trusted engine-run effects stay under
   Section 5.9. (User; same devlog; #420.)
3. **Follow-up issue filing lands human-gated** (Section 5.17): the
   policy-approved path requires a complete enumerated issue-event authority
   profile; Freeside-origin issues never `auto_start`; in a Freeside-seeded
   repository without a current valid profile, all label intake demotes to
   propose. (User; same devlog; #420.)
4. **One durable scheduler owns every deferred check** (Section 5.16): a
   closed kind union, fire-time validation, transactional consumption with
   redelivery, no silent stale-event discard, and no authority from firing.
   Only the scheduler gates first real-backlog use in 1B.0.
   (User; same devlog; #420.)
5. **Post-merge recompute and the frontier projection** (Section 5.18): a
   merge completes a unit only through an exact daemon-recorded binding; the
   projection derives from explicit declarations, renders staleness and
   coverage honestly, and serializes unknown scope.
   (User; same devlog; #420.)
6. **The verification state algebra records honest degraded verdicts**
   (Section 6): waivers exist only inside Failed/NotRun under a closed
   granting-authority set; absent records block; ReadyClean and
   ReadyDegraded never flatten into one boolean downstream.
   (User; same devlog; #420.)
7. **The initiative view ships minimal in 1B.2, and GitHub Projects is no
   longer the all-work view.** Overturns the standing Section 4 statement
   and the former Section 11 Phase 3 initiative-view placement, on lived
   evidence from building Freeside with agents.
   (User; same devlog; #420.)
8. **Phase 1B restructures into internal exits 1B.0 / 1B.1 / 1B.2** with
   real-backlog use beginning during 1B.0 as soon as the minimal loop
   stands. (User; same devlog; #420.)
9. **Provisional contracts are recorded for deferred subsystems** — scoped
   consent grants, external findings ingestion, the pre-publication
   adversarial pass, the readiness registry (Section 5.19) — each re-reviewed
   at implementation. (User; same devlog; #420.)
10. **Review is a durable, Freeside-invoked and Freeside-orchestrated stage
    of the run workflow, with a local Codex invocation as the first
    production ReviewSource; GitHub-native Codex review is demoted to
    best-effort extra evidence that never satisfies the review requirement**
    (Sections 5.3 and 7). Overturns "one primary review source,
    CodexGitHubReview" and reshapes the 1B chain's control-plane-triggered
    Codex review step, per the 2026-07-31 live-run trigger falsification: no
    App-visible trigger path exists, and a human-PAT trigger was rejected as
    a production dependency.
    (User; same devlog; #420, #427.)
11. **The review-anchor fork is carried open, deliberately unresolved**
    (Section 7): pre-publication review versus the current PR-anchored
    chain. Recorded lean: pre-publication with forge checks still gating
    merge. (User; same devlog; #420, #427.)
12. **Plain-English scheduling defers past the 1B exit**, CLI-first,
    sequenced before any conversational surface.
    (User; same devlog; #420.)
13. **Smalls:** the stall heartbeat may only accelerate a stall notice and
    never extends a budget (Section 5.12); CI spend joins the maintenance
    accounting (Section 9); the doctor gains a stored-credential integrity
    probe in 1B.1 (Section 10). (User; same devlog; #420.)

---

## Revision 26

Revision 26 decomposes Phase 1B into build waves and records the operator
client-access decisions. Held from revision 25: everything except the one
statement this revision amends — "only the scheduler gates first
real-backlog use in 1B.0" widens to include the Section 7 review-stage
chain.

New in revision 26 (decider in parentheses):

1. **Phase 1B builds in six waves (3–8) mapped to its internal exits**
   (Section 11's coordination table): loop foundations, the review stage,
   loop depth, convergence and yield, operational closure, the initiative
   view. The table records shape and sequencing; each wave's unit list
   lives in its pinned tracking issue. Phase milestones stay whole:
   internal exits are not sub-milestones.
   (User; devlog 2026-08-01-1643-1b-wave-plan.md.)
2. **The Codex review substrate fronts the build** because #427 depends on
   it, verified against #401/#404/#406/#407 as written: #401 gates 1/2/4/5
   and the #404 base image land in wave 3; a review-scoped selection
   contract, the review ward-topology slice, and #427 land in wave 4, with
   the spine rescoping #406/#407 into review cores and execution remainders
   at wave-4 scheduling. The execution tail — #401 gate 3, the execution
   remainders, #405 if outstanding, #397 by explicit owner decision on
   shadow evidence, then #408 — closes in wave 7.
   (User; same devlog; #397, #401, #404, #405, #406, #407, #408, #427.)
3. **First real-backlog use gates on the review-stage chain as well as the
   scheduler** (Sections 11 and 13, amending revision 25's scheduler-only
   statement): revision 25 itself made review a required workflow stage,
   and #427's declared substrate dependencies put the review chain on the
   minimal loop's critical path. The state algebra and effect-registry
   retrofit stay off that path.
   (User; same devlog; #427.)
4. **The operator client installs Mac-first** (Section 10): direct install
   of a locally built, personal-team-signed FreesideMac with icon and real
   pairing in wave 3; iOS follows mid-1B under free provisioning; the paid
   Apple Developer Program defers to Phase 2 with APNs, because client
   correctness never depends on push (Section 5.14).
   (User; same devlog.)

---

## Revision 27

Revision 27 writes the daemon supervision contract (Section 5.2):
supervision modes by deployment class, exit discipline over a complete
fatal-writer inventory, stop semantics, and the liveness surface. Held from
revision 26: everything; the one sequencing amendment pulls the supervision
core forward from wave 7 to wave 5.

1. **Supervision is mode-scoped** (Section 5.2): Mac-first single-operator
   runs `freesided` as a per-user LaunchAgent registered by the Mac app
   through `SMAppService` (bundled plist, `KeepAlive`, no privileged step),
   superseding the LaunchDaemon-first direction endorsed in devlog
   2026-08-01-2221-supervision-contract-gap.md; the dedicated-user
   LaunchDaemon through the elevation helper is retained as the hardened
   end state. Changed assumptions: real-backlog daily operation begins at
   wave-4 close, two waves ahead of the fix parked in wave 7; Apple
   `container` is per-user tooling with unverified behavior under a
   GUI-less service account; the elevation helper drops off the Mac-first
   critical path entirely.
   (User; devlog 2026-08-05-0001-supervision-contract.md; #453, #454.)
2. **Exit discipline classifies every fatal-channel writer** (Section 5.2):
   durable in-process stops (store and correctness failures, backup
   maintenance, definitively classified doctor or janitor pass failures,
   externally caused failures once persistence is established) never exit;
   a post-bind HTTP serve fault is a restart-safe exit; panics and startup
   failures are involuntary exits. Restart-always is endorsed only over
   this inventory, and the doctor source-error posture deferred by devlog
   2026-07-30-2350-operational-command-packaging.md resolves as a durable
   stop.
   (User; same devlog; #453, #454, #435.)
3. **The stop-wait fork closes on the unlimited side** (Section 5.2):
   SIGTERM with an effectively unlimited exit timeout over unbounded
   credential-lease teardown; a bounded credential-safe teardown is
   deferred hardening, not a tunable; SIGKILL stays crash-equivalent.
   (User; same devlog.)
4. **Liveness is an unauthenticated `GET /health` plus supervised address
   and readiness publication** (Sections 5.2 and 10; api/openapi.yaml): a
   fixed loopback address in the unit file, a `0600` state-directory
   readiness file replacing the one-shot stdout line under supervision,
   the external ntfy probe in 1B.1, and the Mac app's menu bar presence as
   the local surface, with the app owning the local daemon's lifecycle.
   (User; same devlog; #453, #454.)
5. **The supervision core pulls forward to wave 5 by owner fiat**
   (Section 11, amending revision 26's wave-7 concentration for this unit
   only): #454's daemon side and the app-side LaunchAgent and menu-bar
   unit land in wave 5; the external-probe remainder stays in wave 7.
   (User; same devlog; #453, #454.)

---

## Revision 28

Revision 28 resolves the Section 7 review-anchor fork, deliberately carried
unresolved since revision 25, on the day of the first production backlog run
(2026-08-05, recorded on #482). Held from revision 27: everything; the
resolution pins one publication condition and names one deferred capability.

1. **The review anchor is pre-publication** (Sections 1, 7, and 11):
   implement → verify → review → clean: publish; the PR opens already
   reviewed, and forge checks still gate merge. This resolves the fork
   revision 25 deliberately carried unresolved. The internal loop is the
   agent's pre-push work; the PR is the collaboration surface: the PR list
   stays a decision queue, not a work queue; post-publication state is the
   expensive place to be correct (the #496/#514 ready-identity class); PR
   comments are mutable, so the authoritative ReviewRecord lives in the
   store under either anchor, and PR-anchoring would mean building both
   surfaces; and owner drill-down usage is served by computed readiness,
   the run timeline, and structured dispositions. The PR-anchored shape
   stays recorded as the fallback; revisit when real usage shows the owner
   cannot trust review they did not watch. The stage #427 landed
   PR-anchored under the then-open fork; the implementation re-anchor is
   tracked in #527.
   (User; devlog 2026-08-05-1746-review-anchor-pre-publication.md; #482,
   #427, #527.)
2. **Publication carries the disposition history as the EvidencePublisher's
   first slice** (Sections 7, 5.15, and 11): review rounds, final
   dispositions including declined and deferred with reasons, and the
   readiness derivation, so the merged PR is forensically self-explanatory
   on the forge; the owner's condition on the anchor resolution, pinning
   the slice's priority, not gating publication before #525 lands (until
   then the store carries the durable review state; per-finding
   disposition persistence precedes both #525's rendering and any
   reliance on the store as the authoritative disposition record).
   (User; same devlog; #525.)
3. **External review response is a named deferred capability** (Sections 7
   and 11): review activity arriving on a published PR from outside the
   control plane is identity-gated by an external-reviewer allowlist in
   the trust profile, normalized into the finding pipeline with source
   provenance, and drives the standard remediation → reverify → re-review
   cycle under the same convergence policy as internal rounds; it never
   satisfies the Section 7 requirement. Related to #502 as
   re-entry-after-terminal-state triggers.
   (User; same devlog; #524.)

---

## Revision 29

Revision 29 makes the admission effect of every `system_health` item explicit.
Held from revision 28: everything.

1. **System-health admission posture is explicit and immutable** (Sections 4
   and 5.7): every `system_health` item is either `blocking` or `advisory`.
   Advisory observations remain open and operator-visible without blocking
   unrelated unattended admission; blocking items preserve the prior gate and
   are the only items eligible for a validated blocking supersession. Existing
   rows migrate to `blocking`, preserving their historical meaning. Revisit
   when a third posture has a concrete admission behavior that neither posture
   nor a validated supersession represents.
   (User; devlog 2026-08-09-1739-system-health-posture.md; #625.)

---

## Revision 30

Revision 30 binds revoked Codex identity recovery to exact verified evidence.
Held from revision 29: everything.

1. **Revoked Codex identity recovery is command-backed by exact verified
   evidence** (Section 4): the marker remains a `system_health` item and gains
   `resolve_reenrollment` only after its exact latest re-enrollment operation
   is verified and immutably bound to that marker occurrence. The resolving
   command revalidates both records atomically; `acknowledge` remains seen-only,
   and no human assertion can clear the identity gate. Revisit when a provider
   requires additional durable recovery evidence beyond the current digest and
   access-token expiry.
   (User; devlog 2026-08-11-1025-codex-reenrollment-recovery.md; #684.)

---

## Revision 31

Revision 31 inserts finding adjudication between review and remediation.
Held from revision 30: everything.

1. **Every finding batch is adjudicated before remediation authority is
   exercised** (Sections 1, 4, 5.6, 5.12, 5.13, 5.19, 7, 9, 11): an
   immutable, digest-bound FindingAdjudication artifact records a
   per-finding decision — goal relationship, work-unit compatibility,
   and recommended route, with proposal vocabulary reserved for
   model-residue entries — under validity constraints that leave
   `required` no route to a deferred disposition. The engine derives compatibility
   deterministically where mechanically decidable — in-surface remediation
   is presumptively `allowed`, and `allowed` is engine-derived only — so an
   unambiguous in-scope finding routes to the remediator with no model
   call, while the deferral direction always takes adjudication; the model
   residue is a second Section 5.13 ceiling-bounded annotation site,
   separate from the classifier. A required finding incompatible with
   the current work unit parks or replans the run, never defers into a
   ready result. Revisit when wave 6 convergence measurement shows
   credible, material, in-surface findings routinely reaching the model
   residue: the deterministic dispatch predicate is then miscalibrated.
   (User; devlog 2026-08-11-1504-review-finding-adjudication.md; #697.)

---

## Revision 32

Revision 32 makes the wave tracker authoritative for live implementation
status. Held from revision 31: everything.

1. **One open pinned wave tracker is authoritative for live implementation
   status** (Section 11): stable repository documents carry the resolution
   rule, not a duplicate status value. The matching tracker's title supplies
   its wave and internal exit, the Section 11 table supplies its phase and
   shape, and the tracker's Implementation order digest supplies its active
   front. A zero- or multiple-match state fails to human repair rather than
   inference. This keeps status forge-visible and maintained at the same wave
   boundary that already replaces the tracker, without adding a local ledger
   or deriving intent from git history.
   (User; devlog 2026-08-15-1016-status-authority.md; #792.)

---

## Revision 33

Revision 33 records production acceptance identity as an explicit campaign
contract. Held from revision 32: everything.

1. **Production acceptance identity is an explicit campaign contract**
   (Section 5.12): an idempotent initial submit reserves campaign attempt 1;
   specification approval binds its accepted digest; and a terminal retry
   allocates exactly the next attempt while preserving the original source,
   raw publication-byte digest, elaboration root, and approved specification.
   Resume targets one live run and never mints an attempt. This keeps
   operational retry intent separate from specification bytes and makes every
   implementation attempt auditable to its exact parent.
   (User; devlog 2026-08-16-2238-production-attempt-identity.md; #794.)

## Revision 34

Revision 34 gives wave-tracker authority a three-state model. Held from
revision 33: everything.

1. **Wave-tracker authority resolves through a three-state resolver**
   (Section 11): over every pinned issue whose title matches the canonical
   wave-tracker pattern, evaluated before filtering by issue state, exactly one
   open match is active-wave, exactly one closed match is inter-wave, and zero
   or multiple matches are an invalid authority state for spine repair. This
   supersedes revision 32's single-open-match rule, which had no model for the
   legitimate gap between a wave's close and the next wave's planning and so
   treated that gap as broken authority: it let an explicitly authorized
   `Handle #N` session stop and made merge cleanup report reconciliation
   incomplete when there was simply no wave tracker to mutate. Fiat stays
   independent of wave state; only scheduled self-selection needs an open
   current tracker. The wave-boundary procedure keeps exactly one
   wave-title-matching tracker pinned (unrelated standing trackers coexist and
   never count), with the interruption-safe pin choreography deferred to #828.
   (User; devlog 2026-08-17-2108-inter-wave-state.md; #826.)

## Revision 35

Revision 35 ("Managed infrastructure never exceeds convenience"):

1. **Core authority and replaceable infrastructure are an explicit boundary**
   (Sections 2, 5.1): remote reachability, notification delivery, replica
   storage, and external health monitoring are replaceable infrastructure with
   operator-selected reference implementations and possible future
   Freeside-operated managed implementations; managed infrastructure may
   improve reachability, availability, storage, and delivery, but never
   becomes necessary for workflow authority or local operation, and its loss
   never invalidates local state. The one scoped exception is explicit:
   portable-mode replica storage is the oracle for activation fencing and
   the recovery frontier and sits inside the authority trust boundary,
   whoever operates it (Sections 5.1, 5.10). The Section 5.10
   capability-based replica-store contract is the template. The fully
   unmanaged deployment
   (Tailscale, ntfy, local state, operator probe; Section 10) stays
   first-class permanently, and authoritative components get no cloud seam.
   (User; devlog 2026-08-19-2138-managed-infrastructure-seams.md; #858.)
2. **Reachability is not identity** (Sections 5.2, 5.14): Signet is one
   authenticated protocol over loopback, Tailscale (the Phase 1 reference
   mechanism, not an architectural assumption), or a future managed relay;
   every mode presents the same daemon-owned Freeside device credential, and
   a managed service may transport pairing but never enroll a device. The
   deferred relay contract (Section 5.19) bounds any future relay to byte
   transport: no workflow authority, no credential possession or visibility
   (the Signet channel stays end-to-end protected through the relay and
   authenticates the daemon by a control-plane-stable Freeside identity
   independent of relay-controlled PKI), no
   authoritative state, and no Signet bypass; relay loss is reachability
   loss, never state loss. Enrolled
   host identity becomes cryptographically backed, recorded now as a forward
   requirement on the #265 domain contract before any host identity is
   persisted (Section 5.9).
   (User; devlog 2026-08-19-2138-managed-infrastructure-seams.md; #858.)

## Revision 36

Revision 36 ("Cross-round finding identity"):

Revision 36 lands the cross-round semantic finding identity the Section 7
fixed-disposition safety proof was conditioned on. Held from revision 35:
everything.

1. **The fixed-disposition absence proof keys on a deterministic finding
   fingerprint** (Section 7): the identity is `domain.Finding.Fingerprint()`
   over the review source, location path, and whitespace-normalized
   explanation, excluding the invocation, candidate head, run, severity, and
   line range that legitimately change across a work unit's same-base,
   different-head remediation rounds. It is a pure recompute-on-demand
   derivation, never stored, so both rounds compare under one version with no
   migration or schema change. It fails closed when a finding carries no such
   identity, so a finding whose fingerprint cannot be computed is never
   declared fixed; `codex_local` structurally never emits one, because
   `exec.ReviewResult.Validate` rejects an empty-message finding at the source
   boundary. Recorded fail-safe limitations: a reworded re-emission
   under-matches (enters as a new finding), and two distinct same-path,
   same-explanation findings conflate; both directions over-report
   not-fixed and never declare a persisting defect fixed.
   (User; devlog 2026-08-20-2311-cross-round-finding-fingerprint.md; #702.)

## Revision 37

Revision 37 ("Provider accounts are first-class operator objects"):

1. **Provider profiles sit over an unchanged `AuthIdentity`** (Section
   5.4): `ProviderProfile {id, name, provider, auth_identity_id,
   credential_mode, approved_model_configuration, role_eligibility,
   cost_owner, enabled, version}` is the operator-facing, versioned object, bound
   into records by immutable `id` plus version, never by name; credential
   authority stays in `AuthIdentity`, and resolved facts and digests stay
   in the composition manifest and run records. Role eligibility is on the
   profile; role binding is per run or per-project selection, so the
   Section 7 independence check compares provider and identity across two
   selections. Rejected: expanding `AuthIdentity` with configuration
   fields (credential identity and runtime configuration change for
   different reasons); binding a role on the profile (the independence
   check would read a label instead of comparing selections); the name
   `ProviderAccount` (the object does not own the credential).
   (User; devlog 2026-08-21-0405-provider-profiles.md; #863.)
2. **Multi-subscription per provider is supported and selected
   explicitly** (Section 5.4): two identities of one provider are a
   supported shape; selection among them is explicit or per-project
   policy, never silent; cost owner is re-evaluated on every selection;
   the operator owns provider-terms compliance and Freeside attributes
   without endorsing. Rejected: an inferred default profile.
   (User; devlog 2026-08-21-0405-provider-profiles.md; #863.)
3. **Probe output is observation, never authority** (Sections 5.4, 10):
   a credential-bounded account probe records fingerprint, masked label
   (display only), auth and plan type, expiry and revocation, CLI version,
   model snapshot, and last probe and execution; it feeds `system_health`
   items (always `advisory`), proposals, and the operator-facing profile
   projection's display fields only, and preflight, scheduling,
   `max_parallel_executions`, and drivers never read it; the
   profile is one-to-one with its identity and mirrors only its
   provider and enrolled credential mode, both checked at reconstruction
   and selection. The Claude
   pinned-CLI floor is a token digest plus an auth check. Rejected:
   running against operator provider homes; T3 Code's shared Codex
   shadow-home overlay; arbitrary provider environment variables (each
   makes credential state or configuration ambient and unrecorded).
   (User; devlog 2026-08-21-0405-provider-profiles.md; #863.)
4. **Switching is an explicit recorded attempt, never fallback**
   (Sections 4, 5.8): a quota, expiry, or capacity card offers retry under
   a qualified profile, wait, or stop; each switch is a new attempt that
   preserves the original failure and re-evaluates cost owner and review
   independence; preferences become project-policy proposal PRs, never
   remembered defaults; cross-profile continuation defaults to a fresh
   invocation, with a continuation compatibility digest designed as its
   own unit (#873) before #408 merges. Rejected: automatic fallback (Sections 2, 14) and
   learned defaults.
   (User; devlog 2026-08-21-0405-provider-profiles.md; #863.)
5. **Guided enrollment and the gated account probe** (Sections 10, 11):
   `freesided auth add|list|re-enroll|disable|enable` packages the Codex
   import-rotate-snapshot sequence and a guided Claude setup-token capture
   that keeps the token out of argv, history, logs, and client responses;
   re-enrollment is same-account only (checked in the transaction where
   the provider exposes account identity, operator-attested otherwise)
   and always versions the profile, so a different account is a new
   identity and profile;
   the doctor account probe, and `auth doctor` with it, waits on a spike proving the Codex app-server
   probe never refreshes outside the lease. Wave 7 gains the spike as an
   independent unit; `ProviderProfile` is the core type of #406, so
   enrollment, the probe, and the retry card `starts-after` #406, the
   probe also `starts-after` the spike, and the retry card, one unit for
   the implementation, review, and elaboration roles, also `starts-after`
   #408.
   (User; devlog 2026-08-21-0405-provider-profiles.md; #863.)

## Revision 38

Revision 38 ("The egress floor does not move"):

1. **The `provider_only` floor is a credential-containment boundary and does
   not move** (Sections 5.4, 5.7, 14). Capability above it is added as
   narrower, separately priced risk classes and as machine gates, never by
   widening the writer toward general web under `subscription_contained`.
   `provider_registry` (Section 5.4) admits a policy-declared set of
   read-only package-registry authorities through the same CONNECT proxy,
   with no DNS, no attacker-operated host, and exfiltration bounded to what
   the registries' own endpoints accept (the tunnel cannot constrain method
   or path, so a co-hosted write endpoint is a recorded residual); it is
   opt-in per project and its proven allowlist joins
   `supports_enforced_provider_egress`. The hosted agents' default shape
   (egress off or proxy-allowlisted) motivated keeping the floor; Freeside
   stays stricter only where the strictness was buying a human round trip
   rather than containment. Rejected: widening the writer to general web;
   making `provider_web_read` the default; folding the registry class into
   the `provider_web_read` exposure record.
   (User; devlog 2026-08-21-1510-registry-egress-profile.md; #871.)
2. **Dependency changes inside policy rebuild the project image without an
   AttentionItem** (Golden Agent and Project Images, Section 11): when the
   manifest delta is lockfile-consistent, every changed package resolves
   from the project policy's declared registry set (read by the builder
   whatever the writer's profile), and the recipe is unchanged,
   the reusable builder rebuilds from the trusted recipe, reruns the
   networkless positive run and the negative probe, and the run resumes
   against the new digest. Everything else keeps the fail-loud path, and the
   human still reviews the change in the PR diff and provenance record. The
   two follow-on units leave the Phase 2 list and drain in Wave 7, with the
   profile unit `kind:contract`. Rejected: leaving every dependency change a
   human gate; a setup-script phase with open internet as the hosted agents
   run, because the bake step already provides it without a
   credential-holding network phase.
   (User; devlog 2026-08-21-1510-registry-egress-profile.md; #871.)

## Revision 39

Revision 39 ("Admitted agents"):

1. **The agent is an admitted input** (Section 5.4): one operator-authored,
   content-addressed document of four role-free lines (enrollment, route,
   adapter, offer with effort), selected by a lineup line per role, admitted
   in the same five steps every other input is, and recorded with requested,
   admitted, and observed facts plus a behaviour-only treatment digest.
   The stage owns the launch, so any stage runs on any adapter whose proved
   capabilities cover it. New agent × launch pairs start attended; an
   operator's mark in the tree is the approval. Rejected: per-axis policy
   keys for harness, model, and effort (an unreviewed join); a qualification
   ledger with projections and supersession (two proofs suffice); an alias
   and withdrawal registry (the tree is the active set); a catalogue on the
   profile (route-specific availability changes on a different cadence).
   (User; devlog 2026-08-23-0825-admitted-agents.md.)
2. **One identity, many client enrollments; the profile dissolves**
   (Section 5.4). `ClientEnrollment` is identity × harness client × route ×
   auth method with `credential_mode`, each with its own sanitized store and
   append-only generations; the exact store locator leaves `AuthIdentity`;
   the lease stays on the identity and fences the exact store by enrollment,
   generation, locator, and manifest digest. `ProviderProfile`'s approval
   role moves to agents and lineups; `enabled` and `cost_owner` become
   identity fields. Changed assumption since revision 36: one harness client
   per provider account. Rejected: a second identity per client (two leases
   and two budgets on one subscription); one untyped store for all clients
   (the lease would no longer name one exact store).
   (User; devlog 2026-08-23-0825-admitted-agents.md.)
3. **Never silent, not never automatic** (Sections 2, 4, 14). A project
   lineup may name the alternate agent per failure class; the switch is a
   new recorded attempt, carded, with failure-specific eligibility (quota
   needs a different usage pool; two clients on one subscription are not a
   hedge). The human gate stays the default. Changed assumption since
   revision 36: fallback meant an unrecorded swap.
   (User; devlog 2026-08-23-0825-admitted-agents.md.)
4. **Review independence reads lineage, by default** (Section 7): the
   offers' lineage groups differ, at vendor-family granularity, unknown
   failing closed; a project lineup may relax it with a stated reason and
   the record carries which rule applied. Supersedes the provider-plus-
   identity comparison. Switching the review agent opens a new convergence
   segment.
   (User; devlog 2026-08-23-0825-admitted-agents.md.)
5. **pi is the third adapter, via elaboration first** (Sections 5.3, 11),
   on the ChatGPT subscription the owner records OpenAI as permitting
   through third-party tools, with no stability commitment on that OAuth
   interface (the route carries a dated terms basis). Source research on
   pi 0.84.2 replaced a prior design spike: it hard-fails on a read-only
   store at refresh, so admission step 4 and the Codex refresh pattern
   contain it; its severance is flag-complete; its provider ids separate
   subscription from API key. Its pre-adoption gates run against the pinned
   build when the adapter exists. Rejected: sequencing pi behind #408 (it
   is a second consumer of the contract, not a successor).
   (User; devlog 2026-08-23-0825-admitted-agents.md.)

## Revision 40

Revision 40 ("Recommendation-led attention"):

1. **A recommendation is contract, never inference** (Sections 4, 5.13, 9):
   an item may carry at most one
   `recommendation {action, reason, source, provenance, confidence?}`
   selecting one of its own requested decisions. The required immutable
   provenance is source-specific: content-addressed rule digest and input
   digest for `daemon_policy`; judgment site, invocation, and artifact digest
   for `agent_judgment` (the finding-adjudicator type case keeps per-finding
   route provenance in the Section 7 artifact); or policy key,
   resolved-policy digest, and daemon-authored application digest for
   `project_policy`. Each authoritative source record commits to the current
   item's decision-surface identity under Section 4, required to be
   eligibility-independent, telemetry-stable, surface-distinguishing, and
   non-cyclic; #942 specifies and tests the exact mechanism after two inline
   attempts (item-version binding, then an eligibility-coupled own-artifact
   subtraction) were rejected. Creation and
   reconstruction derive eligible source records from current
   authoritative state: exactly one produces the canonical recommendation;
   zero or multiple produces absence, with no precedence or tie-break. The
   stored optional recommendation must equal that exact result. For the unique
   record, the daemon requires its source-to-item association and rederives
   canonical action, reason, and confidence, rejecting any field, source, or
   item mismatch without invalidating the item's action set.
   No recommendation, no
   block: a client never infers one, and offer order carries no
   endorsement. Origin: an external UX review of the clients (2026-08-25)
   and its design response. Rejected: client-side inference from action
   order; caller-selected source; implicit source precedence; per-type ad hoc
   recommendation shapes.
   (User; devlog 2026-08-25-1154-recommendation-led-attention.md.)
2. **Cards render capability truthfully** (Section 9): a client shows only
   the requested decisions it can faithfully collect and execute, records
   filtered actions in drill-down, states not-decidable-here when no
   faithful response is in its capability, and never renders an
   unimplemented action as a disabled control or roadmap copy. Rejected:
   disabled placeholder buttons advertising unbuilt scope.
   (User; devlog 2026-08-25-1154-recommendation-led-attention.md.)
3. **`convert_to_policy` leaves the 1B phone-decidability claim**
   (Section 11): the diminishing-returns card stays decidable via finish
   now, apply-and-finish, and continue-under-policy; turning a recurring
   preference into a project-policy proposal waits for its deferred
   control-plane proposal surface and is hidden, not disabled, until then.
   Rejected: building that surface inside 1B; keeping dead controls under
   the exit claim.
   (User; devlog 2026-08-25-1154-recommendation-led-attention.md.)
4. **Wave 7 carries the attention-presentation closure** (Section 11),
   contract-first: the Section 4 recommendation shape and Section 9 typed
   minimum card facts as one serialized contract unit before producers and
   client adoption; that contract unit must retire `adjudicate` or reassign
   it to an executable `review_dispute` transaction before client adoption;
   transaction closure for the remaining Phase 1 pending actions, including
   `choose_alternate_profile` under #936 rather than #869's alternate-agent
   retry;
   evidence-metadata exposure; pairing identity facts; and the
   comprehension-telemetry contracts the wave-8 exit evaluation reads.
   Rejected: deferring missing facts and dead actions to Phase 3, which is
   advanced interaction, not missing fundamentals.
   (User; devlog 2026-08-25-1154-recommendation-led-attention.md.)

## Revision 41

Revision 41 ("Wave 7 split"):

1. **Wave 7 splits into four outcome waves** (Section 11): the decision
   surface (wave 7), operational closure (wave 8), provider diversity
   (wave 9, split-eligible at planning and realized as numbered waves by
   plan revision), and the initiative view (wave 10). 1B.1 spans waves 7
   through 9; 1B.2 is wave 10. The count follows two constraints, not
   the outcome narrative: contract work serializes repo-wide, so cutting
   one chain across more waves buys no concurrency, and every wave
   boundary costs a whole-repository fresh-context audit. Rejected: the
   single fifteen-workstream row; six waves (two extra audits for zero
   concurrency); revision 40's one-unit slip of the telemetry contracts
   as the only remedy.
   (User; devlog 2026-08-27-2219-wave-seven-split.md.)
2. **The deferral drain is named per row** (Section 11): each wave drains
   only its named clusters, and the long tail binds to Phase 2 or to
   issue triggers. Rejected: an unbounded "sweep-eligible open deferrals"
   clause, which is what made wave 7 a phase.
   (User; devlog 2026-08-27-2219-wave-seven-split.md.)
3. **Operational closure precedes provider diversity** (Section 11): the
   Codex execution driver, the Section 14 capacity hedge, waits one more
   wave because unattended daily operation is the exit claim and the
   adapter is worth building once against the settled vocabulary. #866
   and #867 have no open prerequisite and may start earlier by fiat.
   Rejected: providers before operations.
   (User; devlog 2026-08-27-2219-wave-seven-split.md.)
4. **#868 moves to the provider wave** with its `starts-after` #406
   intact, and #869 follows #408 there. Rejected: revising the dependency
   fields to fit a wave boundary.
   (User; devlog 2026-08-27-2219-wave-seven-split.md.)
5. **Four client gaps become contract units bound to rows** (Sections
   5.4, 5.14, 6, 9): agent and run facts (#979, wave 9), the standing
   stopped-operation indicator (#980, wave 8), device listing and
   revocation (#981, wave 8), and readiness rendering (#982, wave 7).
   Trust-profile review at onboarding stays CLI-only (Section 10), which
   closes that open client question. Rejected: filing them as unbound
   deferrals into a queue of over a hundred.
   (User; devlog 2026-08-27-2219-wave-seven-split.md.)

## Revision 42

Revision 42 ("Advisory instruction paths"):

1. **Reviewer-instruction edits publish as advisory findings** (Sections
   3.1, 5.6, 5.8, 11, 14): the gauntlet still detects every
   reviewer-instruction path as a mandatory, widen-only minimum, but the
   finding lifts with a third disposition, advisory, which never blocks
   and never carries a waiver; the publisher renders the advisories in a
   PR-body section candidate prose cannot forge. The block's independence
   rationale is already met mechanically: the implementing agent and the
   Freeside-invoked reviewer compose instructions from the exact trusted
   base (Sections 5.8, 7; #713), so a candidate's copy cannot govern its
   own review. What remained was that a merged edit governs later runs,
   which the human merge gate already judges. The non-waivable block
   therefore only took routine instruction maintenance out of the loop,
   which the wave-6 exit run's first real work item showed (#835). Every
   other control-plane category stays blocking and non-waivable, and
   advisory is scoped by a domain predicate so a new category must
   choose. Rejected: a human waiver flow (no waiver producer exists and
   the block is terminal, so it is a multi-unit build); a per-repository
   policy key (a trust-profile encoding bump re-records every profile by
   hand); re-pinning the reviewer to the base (already the design); the
   operator-authored PR as the only route (the status quo).
   (User; devlog 2026-08-28-1130-advisory-instruction-paths.md; ADR 0002.)

## Revision 43

Revision 43 ("Decision-surface identity"):

1. **The decision surface is an epoch, not a content address** (Sections
   4, 5.13, 5.14): each attention item carries one daemon-owned
   `DecisionSurface {item_id, epoch, subject, requested_decision,
   pr_head_sha, presented_artifact_digests, digest}` record whose digest
   hashes only the item id, epoch, and structural fields. The epoch
   advances by exactly one when and only when those fields or the
   presented artifact set change, and every recommendation source record
   commits to that digest. The presented set is exactly the union of the
   item's presentation slots; a source-only provenance artifact and the
   policy records never enter it, so eligibility never advances the
   identity. The persisted record is authority: item reconstruction fails
   closed when it is missing or disagrees with the item. Rejected:
   binding to `item_version` (telemetry strands the delivered card);
   content-addressing the presented set minus the derived record's own
   artifact (eligibility-coupled, so the first of two applicable sources
   is stranded); dropping the sibling-artifact surface from the
   commitment (two judgment outputs on one surface collapse to one
   digest).
   (User; devlog 2026-08-28-2036-decision-surface-identity.md; #942.)

## Revision 44

Revision 44 ("Retire the alternate-profile action"):

1. **`publish_blocked` no longer offers `choose_alternate_profile`**
   (Sections 4, 9, 11): the card keeps rerun trust evaluation, inspect the
   trust failure, and stop. Revision 4 meant the action as a per-item pick
   among pre-approved trust profiles whose `pr_execution` mode differs
   (same-repository PR, fork PR, local only): the escape hatch when the
   audited same-repository path is blocked. Which publication path a
   repository uses is repository configuration settled at onboarding, and
   fork versus same-repository follows from whether Freeside can push to
   the repository, so nothing is chosen per run. A choice offered while a
   run is blocked is exactly where the weaker path gets picked under
   pressure, which the no-remembered-defaults and no-automatic-fallback
   rules exist to prevent; the plan already keeps `convert_to_policy` off
   the phone for the same reason. Of the four trust rules only
   `trust_profile_drift` could be helped by a different path, and its fix
   is re-approving the repository's configuration on the Mac, then
   rerunning. At this revision the daemon holds one activated profile per
   repository, never produces `fork_untrusted` or `local_only`, and offers
   the action on no item, so retiring it removes a pending enum member and
   nothing a card renders. Rejected: building the approved set
   (multi-profile approval, fork publication, and local-only handoff:
   three subsystems for one block cause); offering only the current
   profile on drift (a one-item picker over `rerun_trust_evaluation`, a
   decorative control revision 40 forbids); keeping the action pending
   (fails the wave-7 exit). Fork publication for a non-pushable
   repository is deferred as a plain publication feature (#1042). The
   wider finding, that Section 5.5's CI audit is outside an agent control
   plane's job and Section 5.8's protected paths are the control that
   matters, is recorded for its own revision (#1041), not made here.
   (User; devlog 2026-09-01-0841-retire-alternate-profile.md; #936.)

## Revision 45

Revision 45 ("Review drift audit"):

1. **A drift audit joins the review loop** (Section 7, with Sections 1, 5,
   9, 11, and 14): the loop now judges the change as a whole against the
   approved specification, not only the stream of findings. As landed,
   `EvaluateReviewConvergence` stops on a low-value streak, a fixed
   finding's recurrence, or final-review findings, and nothing in the loop
   sees the diff or its growth since round 1, so a run can pass every gate
   one reasonable finding at a time and still end over-built. The daemon
   records per-round diff metrics from round 1, a growth-without-blockers
   rule stops the loop when the diff keeps growing with no credible
   critical or high finding, and a ceiling-bounded audit site returns a
   `DriftAudit` artifact with a `converged`, `over_hardened`, or `stuck`
   verdict and a reversal list. Both knobs are off when unset.
   (User; devlog 2026-09-01-1246-review-drift-audit.md; #1054; #1048.)
2. **The audit reuses `review_diminishing_returns` with new causes**
   (`growth_without_blockers`, `drift_audit`): the human's decision has the
   same shape (finish now, apply and finish, or continue, which runs the
   proposed simplification round when the card carries a validated reversal
   list and an ordinary review round otherwise), and the card carries the
   verdict and reversal list. Rejected: a new `AttentionType`, which grows
   the vocabulary (#936) for no new decision.
   (User; devlog 2026-09-01-1246-review-drift-audit.md; #1054.)
3. **The deterministic floor ships before the model site** so the audit's
   firing rate is measured before it costs anything. Rejected: the model
   pass first.
   (User; devlog 2026-09-01-1246-review-drift-audit.md; #1054.)
4. **`over_hardened` auto-routes into one simplification round** under the
   existing ceilings; a second verdict in the run parks, and
   `drift_audit_route` flips auto-routing to park without a code change.
   Rejected: park-by-default, which turns every verdict into an
   interruption.
   (User; devlog 2026-09-01-1246-review-drift-audit.md; #1054.)

## Revision 46

Revision 46 ("Portable mode and routed-dispute placement"):

1. **Portable mode and host enrollment are Phase 2 work** (Sections 5.9,
   5.10, 10, and 11): Sections 5.9 and 5.10 stated the replica, epoch, and
   host-identity model as current architecture while Section 11 placed the
   movable control plane (#266; its domain contract #265) in no wave or
   phase. Nothing in the 1B exit criteria needs a second host: the claims
   concern attention, unattended operation, and phone-decidable approvals on
   one reference machine, and daemon death is covered by the wave-8 external
   probe, never by takeover. The retrofit Section 5.9 guards against is
   contained, because host identity is recorded there as a forward
   requirement and one host exists. Section 10's Phase 1 reference
   deployment therefore runs standalone, with the conforming replica
   backend arriving beside portable mode. Phase 2's failure-injection and
   restore drills are its natural neighbours. Rejected: #265 in wave 9's
   contract chain, warranted only if a second host must run during 1B.
   (User; devlog 2026-09-01-2231-portable-mode-and-dispute-placement.md;
   #266; #265.)
2. **Routed `review_dispute` execution binds to a trigger, not a wave row**
   (Sections 4, 7, and 11): #1016's route fires only when the adjudicator
   marks a critical or high finding as contradicting the approved
   specification. None has fired, so building the transaction now spends
   contract-chain bandwidth, the binding constraint on every wave, on a route
   with a zero measured rate, against the revision-45 rule of measuring a
   firing rate before paying for a mechanism. The trigger is the first routed
   `review_dispute` that parks a run on the real backlog; it authorizes
   nothing by itself, and on it the spine gives #1016 a contract-chain
   position and schedules it into the open wave, or into the next wave at
   planning. Until then the item offers discuss or stop, and the 1B exit
   records the carve-out.
   Rejected: wave 8's chain directly after #1048, which buys a clean exit
   claim at the cost of the binding constraint.
   (User; devlog 2026-09-01-2231-portable-mode-and-dispute-placement.md; #1016.)

## Revision 47

Revision 47 ("Task vocabulary"):

1. **A task is the unit of requested work, and runs belong to it**
   (Sections [1](../plan.md#1-what-freeside-is), [4](../plan.md#4-the-attention-model), [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts), and [10](../plan.md#10-operations-and-onboarding)): the clients showed every
   execution as a run named by its stage, project, and issue number or
   content hash, so two pieces of work in one project read alike and a
   specification run, its implementation, and each retry appeared as
   unrelated rows. Section [1](../plan.md#1-what-freeside-is) now defines the task once: a requested piece
   of work tracked from intake through specification, execution, review, and
   completion, whose identity persists across specification revisions and
   retries. A run is an execution belonging to a task; a campaign groups
   implementation attempts against one unchanged approved specification, a
   task spans campaigns as that specification changes, and a campaign stays
   execution history rather than a concept the clients lead with, named by
   the Section [10](../plan.md#10-operations-and-onboarding) retry selector; an attention
   item optionally references its task through `task_id`. The same word is
   used in navigation, documentation, the CLI, the domain, and the API.
   Rejected:
   "work item", the plan's prior term, accurate but clunky as a navigation
   label and already overloaded by the per-run work-unit declaration; and
   merging a task's runs into one run, which would break the
   content-addressed run identity that approvals bind to.
   (User; devlog 2026-09-07-0921-task-vocabulary.md.)

## Revision 48

Revision 48 ("Task Scope, Identity, and Naming"):

1. **Task scope follows the undertaking across runs** (Sections [4](../plan.md#4-the-attention-model),
   [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts)–[5.18](../plan.md#518-the-world-model-post-merge-recompute-and-frontier-projection),
   [7](../plan.md#7-review-policy), [9](../plan.md#9-comprehension), [10](../plan.md#10-operations-and-onboarding), and
   [11](../plan.md#11-roadmap-build-order-and-coordination)): attention subjects can name a task;
   final-review items and base-advance watches follow it across retries.
   Proposals use `task_proposal`, WIP counts tasks, and task lineage carries
   follow-up filing and completion. Sync names `Task` and `TaskTimeline`;
   retry/resume gain task selectors.
   WIP counts started tasks through completion or explicit abandonment,
   including waits and final review; unstarted proposals do not reserve slots.
   Run-bound evidence, approvals, clocks,
   execution caps, the `blocked` item, and historical wave rows keep their
   existing scope. The `work_unit_revision_required` enum keeps its name;
   its prose refers to the task's declared scope carried by a run.
   (User; #1206; devlog 2026-09-07-1136-task-design-decisions.md.)
2. **Task identity is opaque; intake idempotency is transactional**
   (Section [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts)): mint a task ID
   and register its project-scoped intake key in one insert-or-fetch
   transaction. Repeated and concurrent intake converge, rollback leaves no
   pair, and identical sources in different projects remain separate.
   Rejected: content-addressing the mutable undertaking and check-then-insert
   intake. Runs and campaigns retain their content-addressed approval
   bindings; a revised approved specification starts a new campaign under
   the same task.
   (User; #1206; devlog 2026-09-07-1136-task-design-decisions.md.)
3. **Names are stored, advisory, and stable**
   (Sections [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts) and
   [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry)): prefer
   the operator heading, otherwise use the advisory namer with an identifier
   fallback. The specifier may refine an agent name once; operator names
   survive. Approval freezes the name, after which only an explicit operator
   rename changes it. Task-name and PR-title fields have separate bounds and
   carry no identity or approval authority. Rejected: repeated automatic
   renaming and sharing one task-name/PR-title field. This settles the source
   note's deferred naming choice without rewriting that note.
   (User; #1206; devlog 2026-09-07-1136-task-design-decisions.md.)

## Revision 49

Revision 49 ("Operator-Declared Publication Branches"):

1. **The operator may declare the exact publication branch** (Section
   [5.15](../plan.md#515-evidence-and-images)): the publication identity still derives
   the default branch and the PR marker. An optional operator-supplied branch
   satisfies repository naming conventions without changing that identity.
   The durable intent binds the resolved name before dispatch; retries and
   recovery reject another branch for the same identity, and foreign refs or
   PR markers remain conflicts. Legacy records and published refs keep their
   identity-derived names. Rejected: reading naming authority from repository
   prose, adding a digest suffix to every declared name, changing the identity
   encoding, and renaming existing branches.
   (User; #1216; devlog 2026-09-07-2132-declared-publication-branch.md.)

---

Revision 50 ("Protected User-Prompt Delivery"):

1. **New Claude invocations receive the complete user prompt through a
   protected file** (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes)):
   Ward seeds at most 1 MiB of UTF-8 input into an owned volume, independently
   observes the root-owned, mode-0400 file and its digest, and journals the
   volume binding before writer creation. The writer mounts it read-only
   outside the workspace; its root launcher opens stdin before dropping
   privileges. Durable delivery mode preserves historical argument limits,
   commands and handoff identities. Rejected: increasing the shell-argument
   bound, promoting user input into system instructions, or treating a
   transport change as retry authority. The pinned Claude 2.1.220 probe
   verified complete user-message delivery; production recovery remains a
   separate work unit.
   (User; #1242; devlog 2026-09-08-1530-protected-prompt-delivery.md.)

Revision 51 ("Same-Run Feedback Successors"):

1. **Published feedback retries retain the run and create new publication
   authority.** The owner approved the bounded recovery chain after prompt
   delivery was repaired. A fresh Retry command preserves the accepted input
   and original failure, and creates a fresh invocation. Its completed export
   starts a separately keyed successor with fresh verification and independent
   review. The successor updates the existing owned PR through an exact-old-head
   lease; historical bindings remain unchanged. Rejected: identical command
   replay as retry, overwriting the original publication task, reusing old
   review evidence, and creating a replacement PR when the target moved or
   disappeared. The existing run-wide review bound remains in force.
   (User; #1246; devlog 2026-09-08-1630-feedback-successor.md.)

Revision 52 ("Approve Remediation After Publication Rechecks"):

1. **Approve grants one new cycle after a recheck needs code changes.** The
   accepted dispute command binds the rechecked task, findings round, and
   remediation continuation. Rechecks and command replay grant no producer
   authority. Successor history and old evidence remain immutable; fresh
   verification and independent review remain under the run-wide bound. An
   unpublished blocked cycle retains its place in the chain, while the last
   published ancestor supplies the exact PR head to update. The owner chose a
   durable acknowledgment-only refusal when no PR exists, instead of granting
   first-publication authority. Completed work also refuses continuation.
   (User; #1247; devlog 2026-09-08-1950-remediation-continuation.md.)

Revision 53 ("Exclude Ignored Build Output From Published Candidates"):

1. **Trusted base ignore rules can exclude new out-of-scope regular files.**
   The owner assigned a deterministic repair after generated build output again
   rejected an otherwise completed live execution. Excluded files never enter
   constructed commits; all other findings and security checks remain intact.
   Tracked files, explicitly allowed additions, and no-change handoffs retain
   their behavior. Candidate and host ignore rules have no authority.
   (User assignment; implementation decision for #1132;
   devlog 2026-09-09-1040-ignored-build-output.md.)

Revision 54 ("Recover Released Imports Across Daemon Upgrades"):

1. **Completed handoff imports do not reauthorize provider execution.** The
   owner assigned recovery of a preserved released result after an upgraded
   daemon's fingerprint blocked its import. Ward must authenticate the release;
   current import policy and the durable import-start marker remain binding.
   Exact backend conformance still gates starting or resuming the provider, and
   publication retains its own current authority checks. Recorded-policy
   fallback after a current import began remains forbidden.
   (User assignment; implementation decision for #1260;
   devlog 2026-09-09-1300-released-import-recovery.md.)

Revision 55 ("Prove Cache-Independent Project Images"):

1. **Successful cache-masked installation requires a complete masked recipe
   proof.** A dependency-free project exposed the old assumption that every
   npm installation needs cached packages. Preserve the negative network-error
   proof for projects that do need them; otherwise prove each trusted command
   in a fresh workspace with both preparation and execution cache-masked and
   network-disabled. Do not classify lockfile shapes or add dummy dependencies.
   (User assignment; implementation decision for #1284;
   devlog 2026-09-10-0955-cache-independent-project-images.md.)

Revision 56 ("Retain Failed Writer Diagnostics"):

1. **Failed writers retain bounded sensitive diagnostics before cleanup.**
   A nonzero exit still forbids source export. Reuse the stopped writer's
   outcome observer and established sensitive-evidence mechanism to retain
   only its declared transcript. Journal the capture disposition before
   teardown; storage failures preserve the source for recovery. This closes
   the diagnostic gap without accepting partial edits or rerunning a provider.
   (User assignment; implementation decision for #1286;
   devlog 2026-09-10-1219-failed-writer-transcripts.md.)

Revision 57 ("API Contract Digest on /health"):

1. **`GET /health` carries a spec-derived contract digest for client/daemon
   skew detection.** The daemon reports `contract_digest` (`sha256:` of
   `api/openapi.yaml`'s exact bytes) beside the build `version`, compiled into
   a daemon constant and a Swift client constant that cannot drift from the
   spec. On a sync read that fails as reachable-but-failing, the client probes
   `/health` and, when the reported digest differs from its own, reports a
   contract-skew state instead of a generic sync failure. Whole-contract
   detection; per-feature gating (#1266), version tolerance, and proactive
   skew polling are non-goals. (User assignment; implementation decision for
   #1265; devlog 2026-09-11-1012-contract-digest-skew.md.)

Revision 58 ("Client Task Submission and the Sketch Round"):

1. **A paired client may submit a task through the command surface.** The
   clients become the ordinary way to start work: a `submit_task`
   `ClientCommand` that reuses `freesided submit`'s intake path and key, so a
   task typed on the phone has the same identity, idempotency, and
   specification workflow as one submitted from the host. The command binds
   to no entity and carries no version envelope; the intake key is its only
   concurrency control. The daemon supplies the resolved policy and
   publication metadata the CLI takes as files, recorded at creation, and a
   `bound_pr_merged` work-unit declaration with declared paths from the
   resolved policy; the client supplies none of them. The composer offers the
   projects the client already knows; a project's first task stays on the host
   CLI until #1332 lists configured projects in the bootstrap. Rejected: a new
   endpoint outside `/commands`, and a conversation before a task exists.
   (User decision; Section [5.11](../plan.md#511-github-integration-reconciliation-plus-intake),
   Section [5.14](../plan.md#514-client-synchronization-and-conversations) test 17;
   #1328, #1330; devlog 2026-09-12-1950-client-task-submission.md.)
2. **A sketch gets a clarification round before a specification.** On a
   submission that leaves outcome, scope, or non-goals unresolved, judged
   from the source rather than its length or headings, the specifier's
   first turn returns owner decisions on the `agent_question` card before
   research or a specification, so a rough idea costs one short inference
   to sanity-check and builds nothing. Prompt guidance under the existing
   output contract; no flag, field, or attention type. (User decision;
   Section [5.11](../plan.md#511-github-integration-reconciliation-plus-intake);
   #1329; same devlog.)

---

## Revision 59 ("First-Acceptance Task Naming"):

1. **The first accepted specification may name an identifier-only task.** The
   specifier's `title` replaces an agent-produced name or the identifier
   fallback once, when the task's first specification is accepted, and never
   an operator name; a revised specification does not rename. When the approved
   body opens with a heading, approval still names the task from it, so a task
   still on its identifier at approval gets its name there, and approval still
   freezes every name.
   This amends revision 48, item 3, which let the refinement touch only an
   agent name and deferred an identifier-only task's first name to approval.
   The owner's #1208 contract chose the wider rule and PR #1326 shipped it;
   the plan follows the contract. Rejected: narrowing the code to agent-only
   refinement, as the PR #1326 review proposed. (User decision;
   Section [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts); #1208,
   #1327; devlog 2026-09-15-0914-first-acceptance-naming.md.)

Revision 60 ("Deliberate Manual Submission Identity"):

1. **New Task always creates new work.** Distinct submissions receive distinct
   tasks, runs, and campaigns even with identical input. Only explicit manual
   Retry reuses a durably saved submission identity. No automatic resubmission
   is authorized. Legacy recorded commands retain their original results and
   replay checks, without inventing missing requested-name data. This reverses
   the same-source reuse rule in revision 58 after the client exit exercise
   showed that it reopened old work instead of creating the requested task.
   (User decision, September 16, 2026; #1366;
   [decision note](../../devlog/2026-09-16-0830-manual-submission-identity.md);
   separate ADR promotion: [#1387](https://github.com/freeside-ai/freeside/issues/1387).)

Revision 61 ("Durable Task Cancellation Requests"):

1. **Stop acceptance and runtime quiescence are separate facts.** A task-wide
   command records an immutable receipt and durable fence without an attention
   item. Its target includes all owned runs and the current work episode.
   Only bound daemon evidence may confirm quiescence; failure retains the fence.
   Global projection-version checks prevent old prepared requests from stopping
   changed work. Runtime enforcement, stopped lifecycle/WIP, and controls remain
   the responsibilities of #1368, #1344, and #1369 respectively. (#1367;
   [decision note](../../devlog/2026-09-16-2100-task-cancellation-contract.md).)

---

## Revision 62 ("Confirmed Cancellation Releases Task WIP")

1. **Confirmed cancellation ends its bound task episode.** Acknowledgement and
   any needed abandonment commit atomically. Task lifecycle distinguishes
   stopped and administratively abandoned work from finished runs. Ordinary
   milestones cannot reopen terminal work; an uncancelled explicit retry that
   needs a slot checks the policy cap and records admission with allocation.
   Run history, receipts, PRs and completions remain intact. Runtime stopping
   and client controls remain #1368 and #1369. (Owner-assigned #1344 contract;
   [decision note](../../devlog/2026-09-17-0830-confirmed-task-lifecycle.md).)

---

## Revision 63 ("Candidate-Bound Public PR Metadata")

1. **Client publication freezes a recipe, then renders a public claim.** New
   client submissions bind a versioned metadata recipe and attribution before
   reserving implementation identity. Publication consumes the current
   candidate producer's separate public-intended account; task names and private
   summaries never supply PR prose. Literal operator inputs remain unchanged.
   Same-candidate recovery reconstructs identical metadata; an authorized
   successor supplies its own whole-change account. (Owner-assigned #1382;
   [decision note](../../devlog/2026-09-17-1430-client-publication-metadata.md);
   [ADR 0003](../decisions/0003-author-client-pr-metadata-from-a-frozen-recipe.md).)

---

## Revision 64 ("Author PR Metadata with a Judgment Role")

1. **A publication-author role writes public PR prose after review; the
   publisher writes any close directive, enacted at merge.** The publication
   author is a first-class judgment role, like the specifier, implementer,
   remediator and reviewer: a refinable prompt and per-role agent and effort
   selection through the admitted-agent lineup, but no workspace or tools and
   advisory authority. It runs once after the final clean review, using
   verification and review outcomes, and its output is stored once and
   digest-bound. Its prose is advisory (never a policy input); unavailable
   inference or a screen failure falls back to the path's deterministic text and
   adds no publication block. The trusted publisher, not the agent, writes any
   `Closes`, and only from a source the daemon can trust to name the resolved
   issue: a daemon-bound `issue_subject` source, or a same-repository
   client-supplied source URL as a human-confirmed recommendation. The closure
   recommendation is an effect-registry proposal approved through the
   `effect_proposal` action, which binds the proposal digest (verified for an
   `issue_subject` source, an unverified recommendation for a same-repo URL); on
   approval the publisher writes `Closes` and merging closes the issue.
   Control-plane inputs (the target repository's template and AGENTS.md) resolve
   from the trusted base, never the candidate head. v2 renders Markdown live
   through a screen at least as strict as v1's, rejecting close and automation
   directives at the body source and keeping cross-references, mentions, raw HTML
   and invented links and images inert. This decides lineup participation for the
   publication author; #900 covers extending it to the other judgment sites. This
   revises revision 63's decisions that client work has no generated closing
   directive, that no inference call feeds publication and that agent prose
   renders only as escaped text; the first real client run (gh-imgup #82) merged
   PR #110 without the `Closes` keyword its target repository's template
   requires, which showed the gap. The decomposed build units are unscheduled
   deferrals; the spine places them in a wave when it schedules them (expected
   1B.1), and this revision does not itself schedule them or edit the Section
   [11](../plan.md#11-roadmap-build-order-and-coordination) table. (Owner-assigned #1414;
   [decision note](../../devlog/2026-09-19-0823-publication-author-site.md);
   [ADR 0003](../decisions/0003-author-client-pr-metadata-from-a-frozen-recipe.md).)

---

## Revision 65 ("Every Agent Activity Is a Lineup Role")

1. **Every agent activity is a role that picks its agent and its prompt
   through the lineup.** A lineup line maps one role to an agent and a prompt,
   each by digest. The agent is the Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency) document, so the harness comes with
   it and is never a separate setting. Every judgment site joins: task namer,
   finding classifier, finding adjudicator, drift auditor, diagnostic, attention
   discussion, and briefer, after revision 64's publication author. Roles sit
   above stages and sites: a stage may hold several roles, a role may span
   several sites, and each site keeps its own authority mode, fields, budget,
   and fail-safe. The deployment lineup lists every role that policy asks work
   from, a project lineup
   overrides single roles, and one role never falls back to another's line. The
   role list is closed and grows by plan revision. Each role has its own prompt,
   admitted by its own digest; a second version is a separate named prompt, and
   prompts carry no per-model or per-harness overlays, which answers the
   question #989 parked here. Experiments are paired, not randomized: every run
   and call records what ran, a judgment call may run as a shadow whose output
   goes only to the advisory store, workspace roles compare before and after a
   lineup change, and percentage and cohort arms are not built. (Owner
   decisions, recorded on #900.)
2. **Wardless roles run on the host behind a per-build no-tools proof; ward
   roles stay in the ward.** What the role's agent can touch picks the launch
   shape, and blocking or failing safe is a property of the role. One wardless
   admission class covers every judgment role: the stage admission steps with
   runner conformance dropped and the call launch proved per adapter build.
   Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Admission, holds the class, the interim hand-audit exception,
   credential handling on the host, the unbound-role rule, and the call record.
   A call has no gate before first use; its site's authority contract bounds
   it. "Not choosable" limits what a model's answer may select, not what an
   operator writes on a lineup line. Review independence is a recorded fact,
   never an admission gate (owner decision; Section [7](../plan.md#7-review-policy)). This supersedes the
   earlier default that the review offer's lineage group differ from the
   implementation offer's unless a project lineup relaxed it, with unknown
   lineage failing closed. The role-key and wardless-admission
   vocabulary is #1421, and #867 `starts-after` it so the first real lineup
   never carries stage-named keys. (Positions from the owner's design discussion on #900, proposed by the
   implementing session and decided by the owner through this revision's
   review; [decision note](../../devlog/2026-09-19-1105-judgment-roles-join-lineups.md).)

---

## Revision 66 ("Post the Approved Specification to the Bound Issue")

1. **The daemon posts the approved public plan as one comment on the task's
   bound issue.** Until now the approved specification lived only inside
   Freeside, so a reader of the issue or the pull request could not see what
   was approved. Section [5.11](../plan.md#511-github-integration-reconciliation-plus-intake) holds the effect. It is engine-run and
   never proposal-gated. A human approve on `spec_approval` is the only
   trigger, so a policy with the gate off posts nothing. The daemon selects
   the target from the label-intake `issue_subject` binding; a client task's
   Source issue link is never a target. The comment is a visibility aid that
   grants nothing; the ledger is the record.
2. **The posted text is a new specifier field, bound by the approval.** The
   specifier emits an optional public plan, bounded at 8 KiB. The summary and
   body are never posted, because they address the owner and may quote research
   and owner answers. The approved specification digest covers the body alone,
   so the public plan is its own digest-addressed claim on the `spec_approval`
   card for a bound task, where the decision's binding set covers it and the
   card's primary layer shows what approving will post. The ruleset `github-issue-comment/1` screens it at acceptance and
   again before dispatch. It adds mention and command-shape rejection to the
   `github/1` and recipe v2 rules. A refused or absent public plan posts the
   daemon-written frame alone.
3. **The record reuses the outbox and inbox ledger; a revision appends.** New
   intent and outcome kinds carry the identity (the approval occurrence: task
   ID plus the resolved `spec_approval` item), both content digests, the
   canonical comment ID, and the state. No table or migration is added. A second approval on one task
   posts a successor comment that names the digest it supersedes, and the
   daemon never edits or deletes a posted comment. A failed post never blocks
   the run. A transient rejection GitHub made before creating anything, or an
   attempt that never dispatched, retries within Section [5.9](../plan.md#59-durability-effectively-once). A definite
   refusal ends quietly. Any other dispatched attempt with no candidate is
   never retried, and only residual ambiguity raises a `system_health` item.
4. **The comment's fan-out is named and bounded.** An App-authored comment
   notifies subscribers and starts `issue_comment` workflows that hold
   repository secrets. The Section [5.5](../plan.md#55-the-ci-trust-boundary) workflow audit now enumerates those
   workflows under `allow_issue_comment_workflows` and digests each one with
   its local dependencies. The daemon rechecks the set and the digests at the
   default-branch tip before each post, and a profile reviewed before
   this revision does not approve the operation. The comment mints its
   own `issues: write` and `metadata: read` token, which only the daemon's
   publisher holds. Every registration requests `issues: write` (Section
   [10](../plan.md#10-operations-and-onboarding); #1416 tracks the owner's grant). Label
   intake never reads comments, so the comment cannot create work. The
   decomposed build units are unscheduled deferrals that the spine places
   (expected 1B.1); this revision does not edit the Section
   [11](../plan.md#11-roadmap-build-order-and-coordination) table. (Owner-assigned #1415.
   The positions are the issue's recommendations as refined by the
   implementing session, decided by the owner through this revision's review;
   [decision note](../../devlog/2026-09-20-0903-spec-issue-comment.md).)

## Revision 67 ("The Publication Author's Pinned-Binding Interim")

1. **The publication author ships on the deployment-pinned binding first, then
   joins the lineup at #1425.** Revisions 64 and 65 made the author a lineup
   role that picks its agent, model and effort like every other judgment site.
   Every such site runs on the deployment-pinned `inference.Binding` today, the
   interim flag path of Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), and #1425 moves them all to
   the lineup together. By owner decision the author joins that interim rather
   than waiting for its own lineup wiring, because the lineup path runs through
   several unmerged units while today's client PRs still carry fixed boilerplate
   and no close reference. The author stays a lineup role in the plan; only the
   order it arrives in changes, and until #1425 nobody can tune its agent or
   prompt per role. Sections [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry) and [5.15](../plan.md#515-evidence-and-images) carry the
   interim; the wardless admission class and role-name lineup keys are unchanged.
2. **The source-issue closure proposal is the first `effect_proposal`
   instance.** Section [4](../plan.md#4-the-attention-model) and the Wave 8 row named
   human-gated follow-up issue filing as the first instance. The closure
   proposal (Section [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry)) now comes first, and follow-up filing reuses
   the same card. This rewords the Section [11](../plan.md#11-roadmap-build-order-and-coordination) Wave 8 clause but
   schedules nothing: it adds, moves, and removes no unit.

(Owner decision of 2026-09-20, owner-assigned #1442; [decision note](../../devlog/2026-09-20-1017-author-pinned-interim.md).)

## Revision 68 ("Policy Approves the Source-Issue Closure")

1. **Verified and recommended closures are approved by project policy at
   publication.** A `verified` proposal (daemon-bound `issue_subject` source)
   and a `recommended` proposal (same-repository client-supplied source URL)
   both get a recorded approval from the project's policy actor, binding the
   same fields a human approval binds (Section [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry)) and superseded by a new
   merge exactly as before. The publisher writes `Closes` for a `resolves=true`
   proposal (a valid `resolves=false` result finalizes `Refs`), and the PR opens
   mergeable.
2. **A `daemon_fallback` proposal publishes `Refs` and holds nothing.** When
   the closure site or its admission fails, the publisher writes the descriptive
   `Refs` or Source issue link, the PR opens mergeable, and at most a
   non-blocking attention item surfaces the missed close for a person to close
   manually after the fact; the item never writes `Closes` and never holds the
   merge.
3. **The human decision survives as a manual override and a policy option.** A
   project policy switch restores the prior behavior (attention item, the
   draft-or-required-check hold); with the gate on, the `effect_proposal` card
   (Section [4](../plan.md#4-the-attention-model)) still lets a person decline or flip a
   policy-approved closure before merge.

(Owner decision of 2026-09-21, owner-assigned #1482; [decision note](../../devlog/2026-09-21-2151-closure-policy-approval.md).)

## Revision 69 ("Prod, Dev, and Ephemeral Environments")

1. **Every instance belongs to one of three environment tiers.** `prod` and
   `dev` are single, launchd-supervised instances; `ephemeral` is any number
   of unsupervised foreground runs, and it is the only tier an agent may run.
   `prod` and `dev` derive every identifier (state root, label, bundle ID,
   display name, port, readiness, log, and credentials paths) from the tier;
   `ephemeral` derives nothing (Section [10](../plan.md#10-operations-and-onboarding), Environments). A two-tier
   `prod`/`dev` shape was rejected because agents need many unsupervised
   instances that share nothing with the operator's own install.
2. **The environment resolves by a fixed precedence and fails closed.** The
   app reads `FREESIDE_ENV`, then the bundle's `FreesideEnvironment` key, then
   the build configuration (`DEBUG` is `ephemeral`); the daemon reads
   `-environment`, and a missing flag means `ephemeral`. An unknown value fails
   at launch.
3. **Non-prod instances never touch prod credentials, ports, or supervision.**
   A `dev` or `ephemeral` instance starts with no publication credentials and
   never names a prod root (item 5 is the one credential exception); a
   host-side runner class runs only under
   `attended_dev` in an `ephemeral` instance; supervised tiers keep fixed ports
   because the app's device credential is keyed by the daemon URL, on the
   Section [5.2](../plan.md#52-the-daemon-and-its-supervisor) reachability addresses; only `prod` carries a remote backup
   destination; and nothing but the installer's re-run stops the production
   label.
4. **`ephemeral` refuses the supervised ports, not every fixed port.** It
   listens on port `0` by default and may take an explicit fixed nonzero port
   other than `7331` or `7332` when a paired client must reach the run, so the
   real-run harness (`scripts/run-real-work.sh`) stays a valid `ephemeral`
   run.
5. **Only an attended real-work run shares the `prod` GitHub App.** Test and
   agent instances never hold the `prod` App's credentials. An attended
   real-work run (today the real-run harness and phase-exit runs) may
   deliberately enroll them into its `ephemeral` instance, because it is real
   work and publishes as the real App. A distinct App for non-prod instances
   was rejected: `dev` need not publish, and real work should publish as the
   real App.
6. **Exclusive locking of supervised databases is deferred until IPC.**
   `locking_mode=EXCLUSIVE` on `prod` and `dev` stays the intended end state,
   the one guard that would not depend on the errant process cooperating. It
   would also lock out Freeside's direct-store clients (`follow`, `submit`,
   and the operational commands), so it waits until they move to a daemon
   IPC transport; until then every tier keeps the default locking mode.
7. **`dev` ships with the first installer change.** The installer's identity
   constants become parameters of the environment either way, so `dev` costs a
   second plist and registration, not a second installer.
8. **A GitHub-side lease between daemons is declined.** Under item 5, two
   daemons share the `prod` App only in an attended real-work run the
   operator starts and watches, so there is no unattended contention for a
   lease to arbitrate. The hardened
   dedicated-user mode (Section [5.2](../plan.md#52-the-daemon-and-its-supervisor)) stays the end-state guarantee.

(Owner-assigned #1499, 2026-09-23. Decision 7 adopts the issue's
recommendation, decided by the owner through this revision's review.
Decisions 4, 5, and 6, and the lease decline's basis in item 8, are owner
decisions of 2026-09-23 made in this revision's review;
[decision note](../../devlog/2026-09-23-0939-environment-tiers.md).)

## Revision 70 ("Shared Tracker Format")

1. **Every tracker follows the shared tracker format.** `docs/tracker-format.md`,
   copied verbatim from the owner's agent-setup skill, fixes the shape of wave,
   feature, and backlog trackers; docs/coordination.md keeps only Freeside's
   additions. A tracker carries start order only: the **Mergeable next**
   projection and the Implementation order section leave the tracker. The
   `merges-after` relation stays in the Dependencies vocabulary, checked at
   handoff and before integration, because open units still use it.
2. **The Section [11](../plan.md#11-roadmap-build-order-and-coordination) resolver identifies the wave tracker by the `tracker`
   label and a milestone, not by title.** Revision 34 matched pinned issues
   titled `Wave N (...) tracking`, which tied authority to a title pattern and
   a non-atomic pin swap. Now exactly one open issue with the label and a
   milestone is active-wave, none is inter-wave, and more than one is invalid.
   Revision 34 rejected "no match means inter-wave" because an unpinned
   tracker looked the same as a missing one; pins no longer carry authority,
   and a lost label or milestone fails closed by shutting the scheduling door.
   The title becomes `Wave N: <Name>`.

(Owner decisions of 2026-09-25, owner-assigned #1548;
[decision note](../../devlog/2026-09-25-1035-shared-tracker-format.md).)

## Revision 71 ("Real-Work Runs Share the Prod App's Authority")

1. **One App, one authority.** An attended real-work run uses the `prod`
   App's publication authority state directory and credentials directory,
   only while it holds the production rig lease, and never a copy of them
   (Section [10](../plan.md#10-operations-and-onboarding), Environments, Rules). Revision 69 item 5 let the run enroll
   the App into its own `ephemeral` store; #1511 showed that each daemon's
   janitor deletes every installation its own authority does not name, so a
   second authority for one App uninstalls the first's installations whether
   or not both run at once. Rejected: a separate App for real-work runs (they
   do real work on real, often public, repositories and should publish as
   the real App); a janitor that tolerates installations its authority does
   not name (it weakens a guard on a destructive path); and running real work
   through `prod`'s own store (the harness isolates runs from `prod` on
   purpose). A real-work build must read and write the authority and journal
   formats the installed `prod` build accepts; the follow-up code unit
   (#1583) enforces that, adds the guard exception, and moves the existing
   real-work App state into `prod`'s directories.
2. **`prod` stays stopped during a real-work run.** Running both at once is
   deferred (#1568). The rig lease refuses to be acquired while
   `ai.freeside.daemon` is loaded, and #1583 enforces the stop for the rest
   of the run. With one shared authority the janitors agree, so revision
   69 item 8's GitHub-side lease stays declined; a lease alone never fixed
   divergent bindings. Because publication identity names neither the
   daemon nor the App (Section [5.15](../plan.md#515-evidence-and-images)), the operator also never runs one work
   unit in both. The `dev` tier and dev-work `ephemeral` instances keep
   running in parallel.
3. **Real-work task records stay in the run's own database.** Folding them
   into `prod`'s history is deferred.

(Owner decisions of 2026-09-28, owner-run #1517;
[decision note](../../devlog/2026-09-28-1715-real-work-app-authority.md).)

## Revision 72 ("Schedule Work by Machine and Account Capacity")

1. **The machine is a scheduled resource.** Every ward container launches
   with a declared CPU cap and memory limit, and each daemon instance's
   declared memory budget bounds their memory (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Machine Capacity). Instances that share
   a host split it between their budgets, because no instance sees another's
   containers. The daemon reserves a launch's size in
   the same transaction as its pool slot and releases it once the launch's
   containers are proved absent, so work that doesn't fit waits under a
   visible hold instead of exhausting host memory. Because no container
   outlives its stage invocation, a task
   waiting on the operator costs nothing, and open tasks need no system-wide
   cap. Rejected: a system-wide cap on running tasks (it counts tasks, but
   memory runs out by containers, and the containers per task vary by role);
   account limits alone (with several accounts they add up past what the
   machine holds, and verification takes no account slot); and
   counting containers without sizes (a writer running a heavy build and a
   seeder that copies files would count the same); and a host-wide
   coordinator across instances (it adds state shared across the instances
   that Section [10](../plan.md#10-operations-and-onboarding) keeps apart).
2. **Memory is reserved, CPU is capped, and the oldest task goes first.**
   Waiting launches get memory in the order their tasks were submitted, with
   no skipping. A size that can never fit fails at once, and a container
   killed at its memory limit gets a card that offers a larger size.
   `prod`'s budget defaults to half the host's memory, other tiers declare
   theirs, and each launch records its
   size, outcome, and peak memory so sizes follow evidence. Rejected:
   reserving CPU (agents mostly wait on the model, so on a 10-core host a
   4-CPU reservation would allow two writers while the cores sit idle); and
   letting smaller launches jump the queue (it fills memory better but lets a
   large launch wait forever).
3. **Execution limits count per usage pool, and calls take no slot.** The
   provider meters quota on the pool, so two credentials on one pool share
   one limit (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), provider concurrency control 2).
   Every ward role that draws on a pool holds a slot, reviews included.
   Each instance counts only its own slots, so instances that draw on one
   pool split its limit between them, the way they split the host (item 1).
   Rejected: a limit per credential (two clients on one subscription would
   get twice the provider's concurrency); and counting calls (a one-turn
   adjudication or naming call would wait behind hour-long writer runs).
   Each site runs one call at a time, so calls exceed a pool's limit by at
   most one request per site (Section [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry)).
4. **Owner evidence and a staged rollout raise a limit.** The owner's routine
   concurrent use of the same subscriptions outside Freeside is enough
   evidence to record a limit above 1, and a staged rollout under normal
   work checks it. This replaces the experimental overlap proof that 1B
   first required. #730 (#1588) adds `freesided set-identity-limit` to
   record a limit. The rollout starts only after #1585, because today each
   Claude writer run holds its identity's mutation lease for the whole run,
   so a second writer fails its stage instead of waiting. Rejected: keeping
   the proof as a precondition (it tests what the owner's daily use already
   shows, and Freeside can't observe provider quota anyway, per
   Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Observation, Never Authority).
5. **Implementation units are filed after merge, with no wave assigned.**
   Pool limits move `max_parallel_executions` and #1588's
   `set-identity-limit` command to the usage pool, and replace the
   `identity_parallelism` hold with a pool hold that names the pool, since
   several identities fill one pool; stored holds stay readable
   (`kind:contract`, `starts-after` #1585, because both change the admission
   capacity path and contract units serialize; it absorbs #727 and #731,
   which fix the same count). A pool takes the lowest limit among its
   identities, so no pool gains concurrency from the move. An identity with
   no pool yet keeps its current limit in a pool of its own that admission
   counts it against, without setting its set-once `usage_pool`; when the
   account is later characterized into a shared pool, that pool takes the
   lowest limit by the same rule, so neither step gains concurrency.
   Ward container sizing passes declared CPU caps and memory limits to every
   launch, records each launch's size, outcome, and peak memory, and names a
   memory-limit kill as its own failure. It first measures real peak memory
   for a writer, a review, and a verification job, checks whether Apple
   `container` returns freed memory before a container stops, and checks
   whether review observer containers run beside the review container. The
   host budget and machine-capacity hold add the memory budget, the
   reservation, the oldest-task-first order, the refusal of sizes that can
   never fit, the card's larger-size retry, and a new hold reason
   (`kind:contract`, `starts-after` #898 and container sizing: reviews
   reserve only once they pass through admission, and a reservation protects
   the host only once the runtime enforces the declared size). The clients
   then name
   the new holds in plain words. A usage brake (pausing work when a
   subscription runs low) stays deferred; #1587 records why and when to
   revisit it.

(Owner decisions of 2026-09-28, owner-assigned #1587;
[decision note](../../devlog/2026-09-28-1800-capacity-scheduling.md).)

## Revision 73 ("Choose the Agent per Task")

1. **A task may name the agent for each ward role.** A task line picks the
   agent for the specifier, implementer, remediator, or reviewer of one task,
   from agents the current tree carries (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Admitted Agents). The
   operator sets it at submission or while no attempt of that role runs, and
   each admission reads the current line. The alternate-agent card still
   overrides one attempt. Rejected: choosing only per project (a lineup edit
   to run one task elsewhere changes every other task too); automatic
   routing by remaining capacity (Freeside can't observe provider quota, and
   the Section [8](../plan.md#8-observability-and-optimization-telemetry) routing policy isn't built; until it is, balancing
   providers stays the operator's choice); and a task-level prompt choice
   (a prompt is control-plane text approved through the tree, and a task line
   is operator input, not an approval).
2. **Only the operator sets a task line, and it never falls back.** An
   issue, a label, or repository content never sets one, because choosing an
   agent chooses which credential runs. A line that no longer resolves fails
   admission and raises the ordinary card instead of running the lineup's
   agent, so a selection is never silent. Rejected: falling back to the
   lineup line (the task would run on an agent and subscription the operator
   didn't pick).
3. **The shadow reviewer and the wardless roles stay on the lineup.** Their
   comparisons key on the lineup line, and a per-task agent would split them.
   Review independence stays a recorded fact (Section [7](../plan.md#7-review-policy), revision 65): a
   task that names one vendor for writing and reviewing shows a same-lineage
   review. Rejected: requiring a different reviewer vendor when the writer is
   chosen per task (revision 65 already declined that gate, so the operator
   can keep working when one provider is out of usage).
4. **Implementation units are filed after merge, with no wave assigned.**
   Task lines on `submit_task`, `freesided submit`, the `task_proposal`
   start actions, and the admission
   snapshot's selection source (`kind:contract`, `starts-after` #1421,
   because task lines key roles by the lineup's role names). The operator
   command that changes a line and the clients' agent picker follow it, the
   picker `starts-after` #979, which shows agent facts in the clients.
   Choosing Codex needs #408; choosing between two Claude subscriptions does
   not.

(Owner decisions of 2026-09-28, owner-assigned #1587;
[decision note](../../devlog/2026-09-28-1830-per-task-agent-choice.md).)

## Revision 74 ("Place the Capacity Work in Waves 8 and 9")

1. **Wave 9 drains a capacity cluster.** Revisions 72 and 73 filed their
   units with no wave, and the bounded drain (Section [11](../plan.md#11-roadmap-build-order-and-coordination)) leaves a
   deferral outside a named cluster in the queue, where it doesn't drain in
   1B. So the wave 9 row now names them: the shared-identity writer lease
   (#1585), per-pool limits (#1596), the host budget and machine-capacity
   hold (#1598), the budget command (#1595), the hold wording (#1599), task
   lines (#1600), the task-line change command (#1601), and the New Task
   agent picker (#1602). Wave 9 fits because the cluster waits on its chain
   (#898, #1421, #979) and serves its exit: provider switching the operator
   controls, and capacity failures that recover through the card. The spine
   still assigns chain positions and may still split the wave; the contract
   units go in the contracts half. Rejected: wave 10 (the initiative view
   shares nothing with this work, and the picker and hold wording would wait
   a wave past their prerequisites); and a new wave (it renumbers the table
   for one cluster).
2. **Wave 8 carries the ward container limits (#1597).** The unit has no
   open prerequisite, and its measurements set the launch sizes #1598
   reserves against, so the budget starts from recorded peaks instead of
   guesses. Rejected: leaving it in wave 9 (the budget would either ship
   with unmeasured sizes or wait on measurements inside the same wave).
3. **#1585 may start before wave 9 by fiat.** Its prerequisite (#730) has
   merged, so once the spine gives it a contract chain position, a `Handle`
   can start it early, as the Codex probe spike can. Recording an execution
   limit above 1 stays the owner's decision.

(Owner decision of 2026-09-29;
[decision note](../../devlog/2026-09-29-0913-capacity-wave-placement.md).)

## Revision 75 ("Filing Recovery Never Retries an Unproven Create")

1. **Follow-up filing recovery adopts the comment rule.** Section
   [5.17](../plan.md#517-follow-up-issue-filing) no longer lets recovery prove absence
   before retrying. GitHub offers no idempotency key for issue creation, and
   a listing can lag, so an empty listing cannot show that a create failed. A
   create now needs the evidence Section
   [5.11](../plan.md#511-github-integration-reconciliation-plus-intake) requires for the
   approved-specification comment: no dispatch-started marker, or a recorded
   definite rejection. A definite rejection, or a transient one whose retry
   bound is spent, ends in a terminal `refused` outcome. An unproven attempt
   with no candidate after the settle interval, two or more candidates, or an
   incomplete listing is residual ambiguity: a terminal `ambiguous` outcome
   for the creation intent and a `system_health` item. An intent adopts a
   candidate only after its own first dispatch, since before it any candidate
   is foreign. It records the IDs of candidates it saw before that dispatch,
   the Section [5.11](../plan.md#511-github-integration-reconciliation-plus-intake)
   pre-dispatch ID set, and never adopts one of them, so a foreign issue
   cannot be adopted after a rejected or unproven dispatch. The intent window
   still bounds a candidate. Rejected: keeping "proves absence" (it names no mechanism, and
   none exists).
2. **An ambiguous filing releases the repository but ends adoption there.**
   Any terminal outcome ends the repository's outstanding intent, so later
   filings go ahead. Because the ambiguous create may still commit and its
   issue would pass a later intent's candidate validation, no later intent in
   that repository adopts a candidate at any step; an unproven attempt there
   is residual ambiguity at once. Rejected: blocking the repository
   until a human settles the intent (it needs a new human action on the item,
   an API and client change outside this revision); and adopting as before
   (a late stray could be ledgered to the wrong proposal, and intake trusts
   the ledger).

(Owner-assigned #1441. The rule is the issue plan's recommendation, decided
by the owner through this revision's review;
[decision note](../../devlog/2026-09-30-1530-filing-recovery-rule.md).)

## Revision 76 ("A Researcher Does the Specifier's Web Search")

1. **The specification stage gains a researcher role.** The specifier writes
   research questions, the researcher searches the web and refines, and the
   daemon stores its report and reinvokes the specifier with it (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), research for the specifier). The specifier still has no web access,
   and the daemon fetcher stays for allowlisted sources. The researcher joins
   the closed role list as a ward role (Section [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry)).
   Rejected: search in the daemon fetcher (every refinement reinvokes the
   whole specifier, up to its iteration bound, which is slow and costly on a
   large model); and `provider_web_read` for the specifier (the stage most
   exposed to injection would hold open web access beside its credential and
   the task).
2. **The researcher runs under `provider_only` with search as its only
   tool.** The #1620 spike showed that the pinned Claude CLI's search runs on
   the provider's servers and its page fetch runs inside the ward, so
   search needs no wider profile and fetching would. The cost is that the
   researcher cannot read a full page. Rejected: `provider_web_read` for the
   researcher (a wider profile for a gain no run has yet shown to be
   needed); and an API key under `api_key_isolated` calling a server-side
   fetch tool (untested, and a second credential type for one role).
3. **The researcher sees only the research questions.** No task text,
   repository, task files, or owner answers reach it, and the daemon bounds
   and secret-scans the questions. The questions remain a channel an
   injected specifier can write into (Section [14](../plan.md#14-risks)). Rejected: giving the
   researcher the task for better search (the whole task would then sit in
   a ward that reads the open web).
4. **Only the lineup picks the researcher's agent.** A task line doesn't
   cover it, because no task has needed its own researcher agent, and the
   alternate-agent card never selects it, because its failures block no
   stage. The plan names no model; the researcher has its own lineup line so
   it can run a cheaper agent than the specifier. The baseline lineup's
   line for it is #1426's to add, and the decision note records the owner's
   pick.
5. **Research is limited and charged to the task.** Policy limits research
   requests per specification run, searches per request, and report size. A
   request adds no specifier iteration of its own. The search limit is
   checked after a launch ends, because the count the daemon trusts is the
   harness's per-model usage record, which exists only then. A launch over
   the limit has its report discarded, and the searches it made stay spent
   and charged to the task. The stage's active-time budget is the only
   thing that stops a running launch.
6. **The researcher has its own launch, and its failure fails safe.** The
   research launch is a second, narrower launch in the specification stage:
   an empty workspace, the questions in, the report out. It is a stage
   launch, not a third shape. A failed request, a missing line, or a failed admission reaches the
   specifier as a typed result and does not block the stage; the last two,
   and a quota, expiry, or capacity failure, also raise a `system_health`
   item. Rejected: blocking the stage
   (a search outage would stop specifications that can go on without it,
   and the owner sees the failed request at spec approval either way).
7. **A report records an observation time, not a retrieval time.** Neither
   Claude CLI web tool records when a page was retrieved (#1620), so each
   finding carries the time the harness received its search result.
8. **The specifier's launch withholds web tools.** The #1620 spike showed
   the Claude CLI's search working from a writer launch under
   `provider_only`, so the profile alone does not keep the specifier off the
   web. The specification launch now requires it, proved per adapter build
   (#1657). Whether the implementation and review launches keep that search
   is left open as #1659.

(Owner decision of 2026-09-29, #1614. Items 2 to 6 are the issue's
recommended answers, decided by the owner through this revision's review;
[decision note](../../devlog/2026-09-30-1830-researcher-role.md). Implementation
is filed as #1656, #1657, and #1658, and the open question as #1659.)

## Revision 77 ("Subscription Usage Visibility Before the 1B.1 Exit")

1. **Basic usage visibility moves from Phase 3 into 1B.1.** The operator sees,
   per identity and usage pool, how much of each allowance window is used,
   when it resets, and when that was observed, and chooses an agent on that
   pool explicitly (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), usage observation; Section [11](../plan.md#11-roadmap-build-order-and-coordination), wave 10).
   Rejected: leaving it in Phase 3 (the operator balances accounts by hand
   today with no reading at all, and Phase 3's evidence-informed routing
   needs these observations before it can act on them); and automatic
   balancing now (an unproven reading driving a switch is the silent fallback
   Section [4](../plan.md#4-the-attention-model) forbids).
2. **A usage observation attaches to the usage pool and keeps five readings
   distinct.** A pool names one of its enrollments as its collector (the
   first by default, changed only by explicit operator reassignment, never
   by silent failover); the collector alone supplies the pool's window
   readings and refresh status, each enrollment may record its own
   availability answer, and one reading per provider window sits beneath
   them, so an unsupported provider needs no synthetic window and two
   enrollments never alternate one status or one window set.
   Credential expiry, usage reset,
   billing renewal, reset credit, and run consumption never share a
   "remaining" or "reset" field, and unknown stays unknown (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)). Rejected: keying by identity (two
   enrollments on one subscription would show one allowance twice); and one
   "resets at" field (a credential that expires tomorrow and a window that
   renews in an hour would be indistinguishable); and reconciling
   per-enrollment snapshots when two enrollments on one pool both collect (a
   merge rule no spike has evidence for, and the source of window flicker).
3. **Observation stays observation.** A reading informs the account usage
   view, the facts beside the agent choices, and proposals; the operator's
   recorded lineup line or task line is what admits an agent, and admission
   never reads a usage observation. A selection whose pool a reading shows
   as exhausted still admits; the provider's own refusal fails that attempt
   as a quota failure and recovers through #869's retry card with the
   reading shown beside it; no usage-specific failure surface is added.
4. **Allowance is a fourth telemetry quantity** beside billable cost,
   reported usage, and quota consumed, joined by pool and time and never
   derived from them (Section [8](../plan.md#8-observability-and-optimization-telemetry)). It counts usage consumed outside Freeside.
5. **Collection and refresh rules** (Section [10](../plan.md#10-operations-and-onboarding)): each provider's path is a
   pinned-build empirical contract settled by its usage spike; an unobservable
   provider reports `unsupported`; a reading past its reset shows as stale,
   never replenished; failed or throttled refreshes keep the last reading and
   back off and never collect through another enrollment instead; concurrent
   refreshes join; a full response from the collector replaces the window
   set and drops windows it no longer reports; partial updates touch only
   the window they name; a replaced generation's reading is discarded; collection never
   redeems a credit, refreshes a token, or writes the auth store.
6. **Usage state is client-visible on its own** (Section [5.14](../plan.md#514-client-synchronization-and-conversations)), reaching
   clients through the revision and heartbeat path without waiting for task
   activity; how an append advances the revision is #1145's decision.
7. **A new wave 10, Subscription Operations, lands before the 1B.1 exit, and
   the initiative view moves to wave 11.** Revision 74 rejected a new wave
   because it "renumbers the table for one cluster"; what changed is that
   this is not one deferral cluster but a feature across four lanes with its
   own contract chain, two spike gates, and an exit proof, none of which was
   in the queue when revision 74 was decided. Rejected: folding it into wave
   9 (already split-eligible on chain length, and its collectors wait on
   wave-9 units #979, #406, and #866); and the initiative-view wave (shares
   nothing with this work). Cost accepted: the 1B.1 exit and 1B.2 slip one
   wave. The owner reads repeated manual account moves as the signal routing
   should absorb (revision 73's note), and chose observation before
   automation because reliable readings are its prerequisite.
8. **The Claude probe floor is an open question, not a settled limit.** T3
   Code (`fd7ee2c3`) reads Claude usage through the Agent SDK's usage control
   request on an idle query and from streamed rate-limit events, and reads
   Codex usage through the app-server's `account/rateLimits/read` and its
   `updated` notification; CLIProxyAPI (`2044a01`) observes both providers'
   rate-limit headers and events passively, keeps each as a replaced snapshot,
   and reaches the providers' direct usage endpoints only through its own
   token store, which Freeside does not have. Unproven for Freeside: the
   setup-token credential, the pinned CLI builds, and the access-only
   snapshot. Two usage spikes settle it; #866 keeps its refresh-safety scope.

(Owner decision of 2026-10-02;
[decision note](../../devlog/2026-10-02-1819-subscription-usage-visibility.md).
Implementation units go under a Subscription Usage Visibility feature tracker;
selection units stay under #1616.)

## Revision 78 ("Decision-First Presentation on Four Card Types")

1. **Section [9](../plan.md#9-comprehension) now matches the visual hierarchy the owner approved.** The
   approved design contradicted Section [9](../plan.md#9-comprehension) in five places, so the client work
   could not start until the plan said what it builds. The changes cover
   `agent_question`, `ready_for_final_review`, `review_dispute`, and
   `finding_adjudication` only; every other item type keeps its presentation.
   The trust rules, the daemon contract, and the action set are unchanged.
   Rejected: building the approved cards against the old text (the plan
   would contradict the shipped cards, and no one could tell a deliberate
   test change from a regression); and restyling every item type (the owner
   reviewed these four cards, not the rest).
2. **Routine coordinates may fold below the decision.** On the four card
   types, verdicts, exceptions, and decision restrictions stay ahead of the
   actions, and run, round, and binding identifiers may fold into a named
   disclosure. No stale, degraded, waived, capability, consequence, or
   commit-plan warning folds, and a mixed group is split, never folded whole
   (Section [9](../plan.md#9-comprehension), Layering).
3. **A finding card shows its message, proposed route, and producer label
   together.** The rationale and the binding and containment facts sit in
   that card's own disclosure, and Accept all dispositions states that it
   applies every proposed route in the bound batch. The daemon and model
   registers stay distinct, and no per-finding approval is added. Section [7](../plan.md#7-review-policy)
   keeps the required parts of an adjudication and leaves their placement to
   Section [9](../plan.md#9-comprehension). This answers #1141's governing-record question: the owner chose
   to show the finding message, so Section [9](../plan.md#9-comprehension) is the record that changes.
   #1107 row 01's budget is unchanged: the action region stays within 520pt
   of the card top at a 560pt card and `.large`. If the approved card cannot
   meet it with realistic messages, the measurements go to the owner through
   #1141; no agent raises the budget.
4. **View PR follows the verdict and the summary on the final-review card.**
   It comes ahead of review history, evidence, and bindings when the client
   supports it. It stays navigation and never resolves the item.
5. **A summary's invocation ID may sit in source details.** On the four card
   types the producer or Unverified label stays beside the prose, and the
   invocation ID and original rendering stay reachable beside the claim
   (Section [9](../plan.md#9-comprehension), Summary Provenance).
6. **A dispute with one claim leads with that claim.** The snapshot sometimes
   carries only one position. The card then shows that claim with its
   Unverified label and no second position, and shows both when both exist.
   It never implies an argument the snapshot lacks.

(Owner decision of 2026-10-02, decisions D03 and D06 to D09 of the
[visual audit handoff](../design/visual-audit-2026-10-02/README.md);
[decision note](../../devlog/2026-10-02-2249-presentation-hierarchy-rules.md).
The client work is #1732 and #1033.)

---

## Revision 79 ("Contract Serialization by Assessed Conflict"):

1. **Contract units serialize by assessed conflict, not by classification.**
   `kind:contract` keeps invoking contract review and verification and no
   longer makes a unit exclusive against every other contract unit. The
   spine assesses each pair and records the verdict in both issues'
   Dependencies fields; a pair nobody has assessed stays serialized (Section
   [11](../plan.md#11-roadmap-build-order-and-coordination), Implementation Coordination). This is the rule the frontier projection
   already applies to the product: declared conflicts block and unknown
   scope serializes (Section [5.18](../plan.md#518-the-world-model-post-merge-recompute-and-frontier-projection)). What changed is the evidence that the
   chain serialized work nothing showed to conflict: Wave 8 holds seven
   contract units in one chain, and Wave 7's exit repair called its later
   links serialization, not dependency. Rejected: keeping the regime and
   retyping queue-order edges (every pair stays exclusive, so nothing runs
   together); and reading different files or a clean merge as independence
   (two contracts can touch disjoint files and still disagree about a
   field's meaning).
2. **At most two contract implementations are active at once**, inside the
   four-front width. `AGENTS.md` (Contract Changes) holds the cap and the
   three conditions for raising it to three. Rejected: starting at three
   (owner review is the bound, and nothing yet shows it keeps up with two).
3. **The sequencing rows keep their recorded orders.** Waves 7, 10, and 11
   now say the spine assesses contract positions at planning. No existing
   relationship changes with this revision; the spine re-assesses pairs as
   separate edits.
4. **The authorization doors are unchanged.** Scheduling and fiat remain the
   only two. Standing authorization for ad hoc trackers is deferred (#1711),
   as is a migration protocol for concurrent contract units (#1712).

(Owner decision of 2026-10-02, #1709;
[decision note](../../devlog/2026-10-02-2238-assessed-contract-serialization.md).)

---

## Revision 80 ("Local Account Facts and Credential-Safe Usage Reads"):

1. **Codex account facts come from stored ID-token claims.** #866's fresh
   baseline answers without a token-endpoint POST, while its near-expiry
   invocation attempts refresh despite `refreshToken: false`. Local decoding
   avoids launching the app-server for facts already in the snapshot. Display
   them as claims from the stored ID token, dated by its own issuance time
   when available, never by the auth store's `last_refresh`. Unknown claim age,
   current revocation, and later plan changes stay unknown.
2. **The safety rule protects credentials, not an attempt counter.** No
   observation may refresh in a way that could change a credential outside
   the mutation lease. Access-only snapshots and `provider_only` egress remain
   mandatory. A tokenless attempt blocked by egress is tolerated, recorded,
   and scheduled around; it is neither mutation nor a successful observation.
3. **The lifetime gate belongs on the network usage read.** #1714 measures
   fresh and near-expiry behavior and fixes a bounded invocation and margin
   beyond the pinned CLI's five-minute refresh window. Insufficient lifetime
   defers collection without admitting or withholding executions. #868 is
   replanned only after this plan revision merges.

(Owner decision of 2026-10-05, #1758, following #866;
[decision note](../../devlog/2026-10-05-1145-codex-observation-boundary.md) and
[ADR 0004](../decisions/0004-read-codex-account-facts-locally.md).)

---

## Revision 81 ("Project Images Bind to Their Environment"):

1. **Environment compatibility replaces exact-base equality.** A project image
   was admissible only at the commit it was built from, so every base advance
   cost a rebuild and a re-pin even when nothing the image baked had changed.
   The image record now carries its environment inputs, and the image serves
   any base that leaves them unchanged (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Golden Agent and
   Project Images). Rejected: keeping equality; and comparing package versions
   alone, which misses installation configuration, the toolchain, and the
   preparation implementation.
2. **Each boundary re-derives the verdict.** Preflight, daemon start,
   publication, and readiness re-entry each read the exact base tree and
   decide again from the immutable image record. Rejected: storing a
   compatibility verdict on the admission, a trust bit no later boundary could
   re-check.
3. **Legacy records stay exact-commit.** A record without environment evidence
   proves nothing about another commit. Rejected: backfilling evidence the
   builder never observed.
4. **Readiness re-entry checks its own base.** A re-entered cycle keeps its
   producer's image on a newer base; it previously checked that image only
   against the producer's base. It now applies the same rule to the base it
   runs on, and a refusal stops that one cycle on an attention item. Rejected:
   a lane error, which would stop publication for every run because one base
   advanced.
5. **The recipe clause refuses a contradiction, not an absence.** A base whose
   tree declares a different recipe is refused. A base that declares none is
   compatible, because the image runs the recipe it baked and approval still
   gates that recipe; repositories onboarded with a recipe supplied outside
   the tree never declare one. Rejected: requiring an in-tree recipe at the
   base, which would leave those repositories unable to reuse an image at all.

(#1230's owner-approved contract, with the owner's recipe-clause decision of
2026-10-06;
[decision note](../../devlog/2026-10-06-0758-project-image-environment-compatibility.md).)

---

## Revision 82 ("The Reason and the Claim Marker on Every Card Type"):

1. **One test places an item's `reason` on every item type.** Section [9](../plan.md#9-comprehension)
   never said where the reason renders, and the refined-interfaces handoff
   retires its labeled Context section (rule R0). The reason stays ahead of
   the actions whenever nothing else there says what it says. It may fold
   into *Recorded Context*, or sit in the card's details alone, when the
   lead, a typed fact, or a revalidated recommendation already says it. A
   labeled claim can stand in only for reason text the agent wrote. A reason
   that carries a notice that never folds keeps its place unless one of the
   first three states the same notice ahead of the actions. A binding
   payload the daemon embeds for its own reconstruction need not be drawn
   there. The card's details always carry the full reason
   (Section [9](../plan.md#9-comprehension), Layering). Rejected: a per-type list of the types that
   may fold (the handoff's frames fold on more types than its ledger names,
   and reasons differ item by item within a type: an effect proposal's
   reason is sometimes a fallback notice that nothing else on the card
   states); leaving the plan silent (each sweep would then decide where a
   daemon sentence may sit below the actions); and a second test between the
   disclosure and the details (both are away from the actions, and the
   details carry the reason either way).
2. **Typed facts stay ahead of the actions outside the four decision-first
   types.** The rule above moves only the reason. Rejected: extending
   revision 78's split to more types, because no refined frame folds a typed
   layer 1 fact on any of them.
3. **A claim's source details may fold on every item type.** Revision 78
   allowed it on four types; rule R7 needs it on all. The source details are
   the claim's invocation ID, the claim's own digest, and its original
   rendering. A digest that is a card fact is not one of them. The producer
   or Unverified label stays next to the prose (Section [9](../plan.md#9-comprehension), Summary
   Provenance). Rejected: reaching the claim digest by extending the
   routine-coordinate split to three more types, which would also permit
   folds that no frame draws.
4. **The Unverified explanation may open on demand, from one control per
   card.** The plan did not say where the explaining sentence prints; the
   client repeated it under every agent section on ten types. The label
   itself stays visible beside each claim. Rejected: leaving the placement
   unstated (the on-demand form would then have no plan text that keeps the
   label visible and the explanation reachable).
5. **No other handoff rule changes Section [9](../plan.md#9-comprehension).** Rules R20, R21, R24,
   R25, and R27 were checked against it and are compatible as written. A
   recommendation still leads with its reason, a `project_policy`
   recommendation still cites its policy key and digest, and the sentence
   that a decision cannot be taken on this client is still required. The
   trust rules, the daemon contract, and the action set are unchanged.

(#1797's owner-approved contract, following the owner's acceptance of the
[6 Oct 2026 refined-interfaces handoff](../design/handoff-2026-10-06-refined-interfaces/README.md)
and decision on its rule R7, both of 2026-10-06;
[decision note](../../devlog/2026-10-06-2147-reason-and-claim-marker-rules.md).
The client work is #1798 to #1803.)

---

## Revision 83 ("Clean-Machine Proof Leaves Wave 8"):

1. **Wave 8 no longer requires the clean-machine proof.** Remove #428 and
   its owner-run prerequisite #1621 from the wave's scope and exit proof.
   The remaining operational alert checks, unattended real-run evidence,
   and fresh-context adversarial review still gate wave closure.
2. **Future placement stays undecided.** Both issues remain open and
   unscheduled. This decision neither makes the proof a 1B.1 exit requirement
   nor grants a permanent exemption from it. Section [10](../plan.md#10-operations-and-onboarding)'s timing
   targets still govern the proof when it runs; the earlier 1A deferral
   remains part of the record.

(Owner decision of 2026-10-07, #1826;
[decision note](../../devlog/2026-10-07-1050-clean-machine-wave-placement.md).)

---

## Revision 84 ("The Blocked Attention Type Is Retired"):

1. **No `blocked` attention item.** The type consolidated external waits that
   passed a waiting threshold, and its one producer raised a second card beside
   a specification approval that was already the operator's signal. Nothing
   raises the type now, and no item of the type is ever open; Sections
   [4](../plan.md#4-the-attention-model) and [9](../plan.md#9-comprehension) lose its rows. Rejected: keeping the type and
   removing only the duplicate beside the approval, which leaves a card kind
   with no producer.
2. **History is kept; nothing is deleted.** A migration closes each open
   `blocked` item as superseded. The API schema and the domain keep the type
   name, its wait kinds, and `blocked_on`, marked retired, so a closed item
   from before the change still loads and shows as resolved. Rejected:
   deleting the rows and removing the name, because sync cannot tell a client
   that an item was deleted and a stored row must still validate when read.
3. **Budgeting keeps two clocks.** Section [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts) drops the waiting
   thresholds and the example workflow's `waiting:` line. A long wait for an
   approval, PR checks, or an external review raises no attention item.
   Rejected: keeping the thresholds and naming a different signal for a later
   unit; nothing implemented the PR-check or review thresholds.
4. **The approval card gains no waiting text.** Its row keeps the age it
   shows today. Notification and escalation for a long wait are separate
   work (#1924).

(Owner decisions of 2026-10-11, #1925;
[decision note](../../devlog/2026-10-11-1145-retire-blocked-items.md).)

---

## Revision 85 ("A Command Controls The Supervised Daemon"):

1. **The lifecycle command is a second sanctioned production path.** The
   operator may run it. A script or agent may run it against `prod` only
   inside a procedure the operator started that names the command: the
   walkthrough's stop before the rig, its restore after the rig, and the exit
   run. Tests, dev scripts, and agents doing other work still never stop,
   unload, or re-register `ai.freeside.daemon`.
2. **The feature carries the material rule change.** The command uses the
   installed app's registration boundary. This revises the 2026-09-26
   menu-only owner decision because the Wave 8 exit run repeatedly stalled
   waiting for menu input that an agent could not provide.

(Owner decisions of 2026-10-13, #1988;
[decision note](../../devlog/2026-10-13-0806-daemon-lifecycle-command.md).)

## Revision 86 ("External Review Decisions Can Continue The Cycle"):

1. **Two external first-round dispute cards execute human routes.** When
   adjudication is unavailable or requires a second decision, the cycle waits
   on `adjudicate_findings`. Its stored human artifact drives remediation or
   records decline/defer and a thread reply. Other endings retain their
   existing actions. Declining every finding can restore readiness for the
   unchanged head.
2. **The card fixes its finding set.** A finding arriving after the card opens
   is answered in a later cycle, never added to an already displayed decision.
3. **Inline findings replace a review's summary at intake.** A review body
   remains a finding only when that review has no usable inline finding.
   Previously stored findings remain unchanged.

(Implementation decisions for owner-assigned #1989, following its plan and
#1016's merged contract;
[decision note](../../devlog/2026-10-13-1315-external-review-decisions.md).)


---

## Revision 87 ("Routed Disputes Ask Only For Unsettled Findings"):

1. **The round binding stays complete; the displayed list may be smaller.**
   A routed dispute asks for a route for every listed finding. Each omitted
   finding must have an entry in the round's first non-human adjudication.
   Omission does not assert that remediation has finished. Human successors
   preserve every omitted entry and the complete finding batch.
2. **The displayed set is stored independently.** Once a dispute becomes
   routed, its displayed finding IDs are immutable and checked on reads and
   later writes. Migration backfills existing full-list cards only after
   validating their old completeness invariant. This prevents removing a row
   from the item body from hiding a requested decision.
3. **The first revision avoids recursive reconstruction.** Later revisions
   preserve the same batch. The subset evidence check refuses a human first
   revision before reconstruction, because human validation reads the dispute
   item itself. The engine remains responsible for selecting the findings
   needing an answer; this unit does not change its selection behavior.

(Owner-assigned #2009 and its approved persistence amendment;
[decision note](../../devlog/2026-10-14-0815-routed-dispute-subsets.md).)


---

## Revision 88 ("Accept Each Adjudicated Finding Independently"):

1. **Keep valid answers when another answer is below threshold.** A routed
   dispute lists only findings needing a person, including any parking routes
   that must be settled with them. A failed call or invalid answer set still
   sends the whole batch to a person.
2. **Record accepted declines and defers before raising that dispute.** Their
   external thread replies can proceed immediately. A human successor keeps
   recorded outcomes and their provenance unchanged.
3. **Wait for the human answer before remediation.** One dispatch combines the
   adjudicator's and the person's fixes. Rounds needing no dispute and Discuss
   revisions keep their existing behavior and choices.

(Owner decision in #1990;
[decision note](../../devlog/2026-10-14-1140-per-finding-adjudication.md).)

## Revision 89 ("A Base Advance Before Publication Re-Enters The Run"):

1. **A pre-publication base advance re-enters instead of ending the run.**
   When the publication audit finds the target base advanced and no
   publication intent is committed, the daemon keeps the head, seals a
   re-entry authority naming its own audited tip, verifies and reviews the
   prospective merge, carries every adjudicated disposition forward by
   finding identity, and publishes against the new base (Sections
   [6](../plan.md#6-verification) and [7](../plan.md#7-review-policy)). The audit stays the only
   base-freshness gate.
2. **The advance costs exactly one re-review, of the prospective merge.**
   It is an ordinary round that counts toward `hard_round_limit`. A
   re-emitted finding keeps its carried disposition unless it was `fixed`
   (a failed prior fix) or its adjudication's bound specification,
   instruction, or policy digest changed at the new base; then it is
   re-adjudicated, with the carried disposition as history. Only new and
   re-adjudicated findings lead to further rounds, through ordinary
   adjudication and remediation. A conflicting merge, or a limit with no room
   for the round, ends the run in `publish_blocked` with hold reason
   `base_advanced`.
3. **Rejected options.** A `publish_blocked` card action that reruns from
   the new base (it needs a person, so a human loop stays exposed to the next
   merge); skipping re-review when the advance touches disjoint paths
   (Section [6](../plan.md#6-verification) binds base-dependent proofs to the base, and
   disjoint files do not prove independence); publishing on the stale audit;
   and a base watch during human gates (it shortens the loss window but adds
   nothing once re-entry exists); and re-adjudicating every re-emitted
   finding (it repeats decisions made under unchanged inputs).

(Owner decision in #2058;
[decision note](../../devlog/2026-10-18-0940-pre-publication-base-advance.md).)

---

## Revision 90 ("`prod` Runs Driverless During A Real-Work Run"):

1. **`prod` keeps running, without a driver, while a real-work run holds the
   production rig lease.** A driverless `prod` never opens the App
   authority's files, so the run stays their only writer and the operator no
   longer stops and restores the installed daemon around a run (Section
   [10](../plan.md#10-operations-and-onboarding), Environments). This revises revision
   71 item 2, which kept `prod` stopped and deferred running both to #1568.
   A driverless `prod` runs no janitor, so the GitHub-side lease stays
   declined on that item's basis.
2. **Both sides enforce it, and neither locks the other.** A `prod` that
   starts while a lease manifest, live or stale, exists refuses a driver and
   the one-shot fake publication. The deputy, once it holds the lease, reads
   the loaded `prod`'s execution mode over its control socket and enables
   execution only for `disabled` or no running `prod`; a `prod` that does
   not answer fails the check closed.
3. **Rejected options.** Keeping the stop (the restore is the step that
   failed the 2026-10-10 exit run); reporting the mode on `/health` (its
   schema is closed and paired with generated clients, a contract change);
   and reading an unanswering advertisement as "not running" (a live `prod`
   with a driver behind a dead socket would pass).

(Owner decision in the #1938 plan comment of 2026-10-14, delivered by #2080;
[decision note](../../devlog/2026-10-20-1013-prod-runs-driverless.md).)

---

## Revision 91 ("Abandonment Closes One Workflow Episode"):

1. **Abandonment closes decisions and advancement without certifying a stop.**
   The operator's command commits slot release, durable episode closure, and
   card cleanup separately. A closure fences its exact admitted start and
   owned runs permanently, including after a later episode starts. Every open
   decision owned by that episode expires without a fabricated decision.
2. **Late results remain history.** Already-started providers and dispatched
   effects keep their authenticated observation and resource-accounting paths.
   Their results grant no readiness, completion, successor, or follow-on effect.
   Closure requests no provider cancellation and releases no execution capacity.
3. **Explicit reattempt remains possible.** An authenticated closed parent may
   replace the terminal-parent prerequisite, with an approved specification,
   operator reason, intact lineage, no cancellation fence, and atomic cap-checked
   admission. Ordinary submission, Resume, and queued decisions cannot reopen it.
4. **Partial failure stays visible.** The command reports each committed step
   and an exact episode repair selector. A failed cleanup cannot undo closure;
   a delayed repair cannot abandon newer work. Migration infers no closure
   from old abandonment facts because Stop and intake share their writer.

(Owner decision in #1993, 2026-10-20;
[decision note](../../devlog/2026-10-20-1030-workflow-episode-closure.md).)

---

## Revision 92 ("Claude Review Routes Now; Freeside Follows gh-imgup"):

1. **Claude review routes by owner decision.** #397 is authorized without
   shadow-arm evidence; the Section [7](../plan.md#7-review-policy) sequence and
   Section [11](../plan.md#11-roadmap-build-order-and-coordination) row 9 no longer gate
   it, and a same-lineage pairing is shown on every card and record under
   revision 65. Rejected: waiting for shadow evidence (never
   gathered, #1001, and automatic Codex review of Freeside's own PRs is off,
   [decision note](../../devlog/2026-10-21-0848-retire-codex-reviewer.md));
   making independence a gate (revision 65 made it a preference).
2. **Freeside follows gh-imgup, daemon-first.** The trigger is the first
   completed unattended gh-imgup run; the onboarded paths are `daemon/`,
   `api/`, `scripts/`, and `docs/`. Rejected: "after the path works" with no
   trigger; onboarding `app/` without a macOS execution class; managing
   control-plane paths (the accepted hot spot stays operator-authored).
3. **Go is a second project-image toolchain.** Keyed by the `go.mod` of the
   module the image names (Freeside's is `daemon/`, since it has no root
   `go.mod`), with the module cache and the recipe's lint binary baked in so
   `bash scripts/check.sh daemon` runs networkless; that module's `go.mod` and
   `go.sum` join the environment inputs; `go.mod` and `go.sum` deltas stay
   refused until project-image upkeep (#1999) covers Go module changes;
   implemented by #2115. Rejected: a hand-built Freeside image outside the
   builder (it skips the ward gate and provenance); admitting Go module deltas
   through the lockfile gate before upkeep covers them.
4. **macOS execution stays open.** Recorded: the class is needed for
   Freeside's `app/` and for Straylight; a Virtualization.framework backend is
   capped at two guests per host by the macOS software license; the choice
   between that backend and the Section
   [5.2](../plan.md#52-the-daemon-and-its-supervisor) dedicated-user tier is
   unresolved. Rejected: choosing now.

(Owner decisions of 2026-10-21, #2113;
[decision note](../../devlog/2026-10-21-1215-claude-review-and-bootstrap.md).)

---

## Revision 93 ("Contract Assessments By The Creating Or Fiat Session"):

1. **The creating or fiat session places a contract unit.** The session
   that creates a `kind:contract` unit, or receives its `Plan #N` or
   `Handle #N`, records each missing assessment against a contract unit
   holding an active claim or planning reservation, on both issues, with
   `starts-after` for any pair it cannot assess; the write is part of its
   assignment. The spine still assesses against every scheduled or active
   contract unit when it schedules a unit. A planner writes the lines
   before its reservation. A recorded `starts-after` between two contract
   units no longer holds back planning in either direction, and a
   dependent's reservation no longer blocks its prerequisite's claim. No
   independence is recorded against a partner mid-planning. Unchanged: the
   cap of two, the serialization of unassessed pairs, the record's form,
   and the two authorization doors. Rejected: keeping a separate spine step
   with planning failing closed, because nothing triggers that step when
   fiat follows creation (#2115 against #2111, 2026-10-21).

(Owner decision in #2119, 2026-10-21;
[decision note](../../devlog/2026-10-21-1256-fiat-session-contract-assessment.md).)

---

## Revision 94 ("Execution Hosts"):

1. **Launches may run on enrolled hosts besides the daemon's.** An execution
   host is a runner backend served by a runner, the daemon binary in a runner
   role installed as an ordinary Freeside installation, which holds no durable
   state and no forge credential. The runner connects out to the control plane's
   Tailscale-bound endpoint and opens no listener; the enrolled host keys
   authenticate the session, Tailscale only carries it, and the Section
   [5.19](../plan.md#519-deferred-subsystems-provisional-contracts) relay later changes
   only the connector's target. The daemon host composes the runner in-process
   and runs no separate runner process; the control plane keeps the journal,
   seeding, export authentication, the gauntlet, and publication (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Execution
   Hosts). Rejected: a second daemon per host; a Section
   [5.9](../plan.md#59-durability-effectively-once) standby, which serves no work; driving
   `container` over SSH, because the proxy, the gate's proofs, and the suite run
   where the runtime is; a runner that listens on its own address; a separate
   runner process on the daemon host; a separate runner binary;
   kubernetes-sigs/agent-sandbox, Nomad, and Warren as the spine.
2. **The enrolled host record carries a role and lands with execution hosts.**
   #2162 lands the host identity with `control_plane` and `runner` roles; #265
   builds epoch, frontier, and replica on it. Enrolling a runner is never
   activation.
3. **Credential posture: the volume on each owner-held host; injection reaches
   execution hosts as control-plane injection.** The identity enrollment
   transaction authors each identity's credential volume on every enrolled host
   over the runner session. Proxy injection (#2175) reaches an execution host
   with the runner terminating and the control plane substituting, so the host
   never holds the token; it gates any host the owner does not physically hold,
   and the Linux host waits for it. Rejected: relaying CONNECT to the daemon
   host's proxy as a credential measure, since the token stays in the writer.
4. **Placement by eligibility, then local-first; budgets per host; an
   unreachable host is held, not retried.** Declaring a host lost is the
   operator's exception to the single-writer rule and names the identities to
   rotate; a lease-mutating identity is pinned to one host. Rejected:
   remote-first placement; automatic failover of a running launch, which would
   start a second writer under a held identity.
5. **Start triggers are recorded and the units are fenced.** Capacity measured
   from recorded holds once #1598 merges, a capability the daemon host lacks, or
   interactive use; the Linux desktop waits for #2175 and control-plane
   injection, multi-arch images, and a `linux_vm` backend. Tracker #2161; units
   #2162 to #2168.

(Proposal of 2026-10-22, decided by the owner at merge;
[decision note](../../devlog/2026-10-22-1042-execution-hosts.md).)

---

## Revision 95 ("Provider Credentials Injected At The Proxy"):

1. **The writer holds a placeholder.** `subscription_injected` is the end
   state for provider credentials: the vendor CLI runs unmodified with a
   per-run placeholder, and the run's daemon-host proxy terminates provider
   TLS under a per-run CA, substitutes the identity's token on the declared
   provider authorities and paths only, refuses credential shape anywhere
   else and every refresh or account path, and records every substitution
   (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)).
   Per-run issuance is structural: one proxy per run, mapping discarded at
   teardown. Registry authorities stay opaque tunnels. No image change: both
   pinned CLIs trust an operator CA through an additive variable and pin no
   provider certificate. Rejected: short-lived file-based tokens as the
   multi-host answer (a file token is usable from any host for its
   lifetime, however short); a plaintext gateway through the CLIs' base-URL
   variables (it changes the pinned CLI's own code path; kept as the
   fallback if a CLI refuses the CA); a daemon-lifetime CA (a durable secret
   for no gain); setting the replacing trust variables, which would break
   registry egress.
2. **A new capability, a new mode.** `supports_proxy_credential_injection`
   is additive and proven by its own conformance probes;
   `supports_enforced_provider_egress` keeps its meaning, because persisted
   admission records re-gate by name. `subscription_injected` is a stronger
   class than `subscription_contained`, never a silent downgrade of it;
   `api_key_isolated` reuses the path. Rejected: redefining the egress
   capability.
3. **The proxy adds no principal.** The daemon already holds every token,
   refreshes Codex tokens, composes prompts, and reads transcripts; a
   compromised proxy is the compromised daemon host. New surface: the
   daemon's HTTP stack on the writer's bytes, bounded by the contract unit,
   and a terminating listener that admits only the run's network (Section
   [5.8](../plan.md#58-control-plane-trust)). The credential volume stays the control
   plane's at-rest store; an injected run mounts none and no execution host
   receives one: there the runner terminates under the per-run CA and
   forwards over the runner session, and the control plane substitutes and
   originates the provider connection, revision 94's control-plane
   injection (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Execution
   Hosts). Rejected: relaying the writer's opaque TLS bytes to the control
   plane's listener, which would make that token-holding listener admit
   remote connections.
4. **Sequencing.** Two spikes first (#2173, placeholder acceptance and
   token placement per host and path on the pinned images; #2174, provider
   acceptance of the daemon's TLS client), then one contract unit (#2175,
   `starts-after` #397). Phase 2 by default; fiat pulls it forward for the
   first host the owner does not physically hold, which is the Linux
   trigger revision 94 names. The owner-held MacBook increment proceeds on
   `subscription_contained`.

(Proposal of 2026-10-22, decided by the owner at merge;
[decision note](../../devlog/2026-10-22-1100-proxy-credential-injection.md).)

---

## Revision 96 ("Linux-First Cores, A Credential-Free macOS Verifier"):

1. **Swift projects are managed Linux-first.** Writers, reviewers, and
   specifiers for a Swift project run in Linux wards against a Swift project
   image, and macOS is a verification tier used as briefly as possible. A
   project qualifies once its core modules build and test on Linux with the
   Apple-only modules declared in its manifest; Freeside's `app/` (#2182)
   and Straylight each need a module split first. Rejected: developing on
   macOS in VMs (the two-guest limit is a per-host kernel quota,
   `hv_apple_isa_vm_quota`, and the reference host cannot hold two Xcode
   guests); a KDK kernel with SIP off to lift the quota.
2. **A credential-free macOS verification executor is admitted in
   `unattended`.** The runner's verification room on a macOS execution host
   (revision 94: the daemon host in-process, or a second Mac in the runner
   role), pooled unprivileged accounts as slots, and four live-probed
   confinements per job: a network-denying sandbox profile plus per-uid
   packet-filter rules, write confinement to the job directory, a
   digest-keyed offline dependency cache that fails closed, and a home
   reset. It holds no credential and no placeholder, so it sits outside the
   credential modes; it plugs in at the verifier's room seam and declares
   `supports_credential_free_host_verification`; the Section
   [10](../plan.md#10-operations-and-onboarding) host-side rule names it as its one
   exception. Gated by two spikes on the reference host (2026-10-22):
   SwiftUI `ImageRenderer` rendered in a session-less slot with zero
   displays, and per-uid packet-filter rules dropped off-host TCP, direct
   IP, and direct DNS but not loopback or the system resolver, which the
   sandbox profile closed. Rejected: a host-side writer now (it runs an
   agent outside the ward boundary and, until `subscription_injected`
   lands, holds the token as a file; revision 95 is what makes one
   defensible later); verifying in macOS VMs (the quota and memory above);
   relying on the packet filter alone.
3. **UI writers wait for a VM or second-Mac tier.** Writer work that needs
   macOS itself is not served by the executor: a writer in a VM guest holds
   its token under `subscription_contained` as a ward does, and a host-run
   writer context waits for `subscription_injected` (revision 95). Phase 4
   keeps the tier, and the bootstrap exception narrows to SwiftUI work that
   needs a macOS writer. Rejected: scheduling the tier now.
4. **Swift is a third project-image toolchain.** Keyed by `Package.swift`
   and `Package.resolved` of the named package directory, with the
   dependency closure baked as bare mirrors, including submodules and the
   platform-conditional packages the lockfile does not pin, discovered by one
   proxied resolution and proven networkless; implemented by #2183.
   Rejected: trusting `Package.resolved` as the complete closure (the
   Straylight experiment showed it omits OpenCombine and GRDB's SQLiteLib
   submodule).

(Owner decisions of 2026-10-21 and 2026-10-22;
[decision note](../../devlog/2026-10-22-1205-macos-verifier-executor.md).)

---

## Revision 97 ("No Attended First Run"):

1. **A new agent runs under the deployment's operating mode from its first
   launch.** Admission's five steps (resolve, selected, proved, credentialed,
   snapshot) are the whole gate. The attended first run of a new agent ×
   launch pair, the unattended-eligible mark beside the agent in the tree,
   and the admission snapshot's attended flag are removed; the daemon
   enforces them until the follow-up contract unit #2265 lands. The
   operator's look moves after the fact, to the admission snapshot and the
   run record, where revision 65 already put it for a call. Rejected:
   keeping the rule (under the lineup every model or effort edit is a new
   pair, so each one-step experiment forced an attended run, and the Wave 8
   exit run's rehearsal refused a cross-role task line unattended because a
   writer agent is marked only for its own role's launch, #1616 exit line
   4); narrowing
   it to adapter or harness build changes (the adapter suite per build
   already proves those, and a model or effort change is the experiment
   itself); an advisory item on each new pair's first unattended run (one
   item per effort tweak, naming nothing the admission snapshot does not).

(Owner decision of 2026-10-24 on #1431;
[decision note](../../devlog/2026-10-24-0927-drop-attended-first-run.md).)

---

## Revision 98 ("Project Images Keep Themselves"):

1. **Freeside keeps each project's image in service.** A permanent
   trusted-config job, image upkeep, checks the image at the default-branch
   tip on a tip advance, at daemon start, and on the doctor's schedule. An
   admissible image needs nothing; a delta the policy-gated rebuild's gate
   admits is rebuilt and admitted with no AttentionItem, and the gate now
   also runs on a toolchain-only delta (both manifests equal), which is what
   a daemon upgrade produces. Rejected: leaving each case to an attention item
   a human resolves by hand (a manual `freesided onboard`, or running the
   earlier binary until tasks drain, #1784), because a reviewed PR or a
   tapped card is the normal Freeside loop and a chore outside it is not.
2. **A refusal by a policy clause alone ends in one adoption card.** A
   changed recipe digest or an undeclared registry authority at the tip
   raises a card bound to it. Approving the card opens a Section [4](../plan.md#4-the-attention-model)
   project-policy proposal, merging that proposal is the adoption, and the
   builder then builds a new image under the adopted policy. Recipe approval
   and the registry set are trusted project policy, so the adoption has to
   pass the Section [5.8](../plan.md#58-control-plane-trust) control-plane gate. The owner's original choice, a
   one-tap `effect_proposal` into the trust profile, would have changed
   policy outside that gate. Rejected: an agent task for
   every refusal (the change is already in the repository and needs a trust
   decision, not a code change).
3. **A refusal that needs a repair opens a maintenance task through the
   submission primitive.** The daemon submits it with a daemon origin, the
   refusal record as its source, no bound issue, and `bound_pr_merged`
   completion; specification approval and the merge gate apply as for any
   task. Its base is the refused tip, so its writer is the one exception to
   composition's admissibility check: the refusal record stands in for
   verifying the base, and the candidate is verified in an image built and
   proven at the candidate head. Rejected: Section [5.17](../plan.md#517-follow-up-issue-filing) issue filing (a
   human-gated fan-out whose issues are propose-only, so it adds two gates
   and no information).
4. **Each repository has one admitted-image pointer per agent base.** Only
   the trusted builder advances it; image records stay write-once and every
   boundary still re-derives its verdict. Rejected: keeping the daemon's
   single configured image (one image cannot serve two projects or two agent
   bases, and advancing it means an operator restarting the daemon with a
   new flag).
5. **Work holds while a resolution is pending.** A task waits under a
   visible hold until an admitted image serves its base. #1784's blocked
   outcome narrows to a refusal with no pending resolution. Rejected: blocking at once (it strands
   work the job is already resolving).
6. **A Go module delta stays refused and gets its own gate unit**
   (#2337). Rejected: admitting it at the tip under upkeep (the gate's
   delta rules read npm lockfiles only, so admitting a `go.sum` change would
   widen the gate past what it checks).
7. **Agent-base upkeep is designed now and scheduled later** (#2338).
   Rejected: building it in row 12 (it needs Freeside onboarded against its
   own repository first).
8. **Image upkeep is Section [11](../plan.md#11-roadmap-build-order-and-coordination) row 12, in 1B.2,** and the 1B exit
   evaluation moves to that row. Rejected: a Phase 2 bullet (unattended operation does not
   hold over time without it); folding it into row 11 (the initiative view
   shares no code with it).

(Owner decisions of 2026-10-13 on #1999;
[decision note](../../devlog/2026-10-26-1057-project-image-upkeep.md).)

---

## Revision 99 ("Claude Capacity Before Provider Diversity"):

1. **Two Claude subscriptions, not the Codex execution driver, are 1B's
   execution capacity.** The Codex execution tail (#406, #407, #408, #873,
   #868, #1718) and pi (#895, #897) move to Phase 2; Codex review stays as
   built, and #408 still follows #397 when it returns. Rejected: keeping the
   tail in wave 9 (with the Codex plan downgraded, a hedge that holds
   contract-chain slots through four units delays Freeside's own
   onboarding); dropping Codex altogether (review on a second vendor is
   still the independence Section [7](../plan.md#7-review-policy) prefers).
2. **A router above admission reads usage readings and failures and writes
   the task line; admission reads only the line.** This overturns revision
   77's rule that no reading selects an agent. The balancing the owner did
   by hand is the daily interruption Freeside exists to remove, and the
   layering keeps every switch a recorded fact that names its reading.
   Rejected: routing on failures only (it cannot empty one subscription
   before its reset on purpose); routing inside admission (admission would
   read a reading, and the line would stop being the one authority).
3. **The routing policy and task lines are operator settings, set from a
   client.** This narrows the rule that clients never edit settings: an
   operator setting chooses among credentials the committed lineup already
   approved and approves none, the class task lines already opened. Other
   configuration still passes the Section [5.8](../plan.md#58-control-plane-trust)
   gate. Rejected: policy in the committed agent tree (a PR for every
   change of preference); an approval card per change (the operator is the
   one deciding, so the card would approve its own author).
4. **The usage record, collector, and account usage view move from wave 10
   into wave 9; wave 10 folds.** The owner decides on how full each
   subscription is, and the router needs the record anyway. Rejected: facts
   beside the retry card only (that answers why nothing runs, not the
   decision the owner makes).
5. **The Claude quantitative usage spike runs first, and the view's shape
   follows its result.** Only status and reset per window are proved
   (#1713). Rejected: planning the view on a used share nobody has proved.
6. **Freeside's own onboarding, `daemon/` first, is wave 9's exit proof,
   and the proof consumes no real allowance.** The real run proves the
   ordinary path; a seeded exhausted window or an injected refusal proves
   the fallback, as wave 8's fixture passes prove its alerts. Rejected:
   onboarding all four paths at once (the baked recipe verifies only
   `daemon/` networkless); draining a real subscription to prove the
   fallback.

(Owner decisions of 2026-10-26;
[decision note](../../devlog/2026-10-26-1238-claude-capacity-before-provider-diversity.md).)

## Revision 100 ("Write Published Text in the Target's Terms"):

1. **A published PR's source reference is the bare `Closes #N`, `Refs #N`,
   or descriptive link for both closure provenances.** Section 1B.1 no
   longer marks a recommended close in the PR body. The proposal keeps its
   provenance, and the `effect_proposal` card shows it when the human gate
   keeps one. The pull request's readers are the target repository's
   maintainers, and the mark read as pipeline jargon: wrong on a CLI run
   ("the client") and naming no one ("the approver"). Rejected: keeping
   the sentence; rewording it in the target's terms (either provenance is
   approved before the line is written, so the maintainer has no use for
   the distinction). Accepted gap: on the default policy no operator read
   shows a policy-approved close's provenance until #2359.

(Owner decision of 2026-10-26 on #2349;
[decision note](../../devlog/2026-10-26-1507-plain-source-reference.md).)

## Revision 101 ("Approve Image Policy Into the Daemon"):

1. **Approving an image-policy adoption card is the adoption.** The daemon
   records the card's exact recipe digest or registry hosts in its own
   trusted policy, for the card's repository only, and project-image upkeep
   then builds a new image at the tip under it, with the positive run and
   masked-cache proof, as onboarding does (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes)). Section [5.8](../plan.md#58-control-plane-trust)
   names the approved card as a reviewed change to recipe approval and the
   registry set, beside the operator's own edit; an adopted host still meets
   Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)'s public-registry criterion. This returns to the
   owner's original choice on #1999, which revision 98 departed from.
   Rejected: revision 98's route, where approving the card opens a Section
   [4](../plan.md#4-the-attention-model) project-policy PR and merging it is the adoption (recipe approval
   and the registry set are operator host configuration, not repository
   files, and no daemon code implements that path, so the PR has no
   target); moving both keys into a repository-hosted control-plane tree
   and building the Section [4](../plan.md#4-the-attention-model) PR path first (a new policy tree and a new
   path, for a decision the card already carries).

(Owner decision of 2026-10-27 on #2335;
[decision note](../../devlog/2026-10-27-1236-adoption-card-daemon-policy.md).)

## Revision 102 ("Go Modules Resolve From One Proxy"):

1. **A Go image's build fetches modules only from `proxy.golang.org`, and
   that host is the authority the policy-gated rebuild checks for a Go
   module.** The cache-warming step pins `GOPROXY` to the proxy with no
   `direct` fallback, drops any inherited Go environment file, and clears
   the private and insecure lists, so a candidate's `go.mod` and `go.sum`
   choose which module versions are fetched but never where from. The gate
   then admits a `go.mod` or `go.sum` change whose required modules
   `go.sum` pins, when the registry set declares the proxy (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes)), lifting revision 92's refusal of every Go dependency change. A
   `go.sum` checksum mismatch, a module version the proxy answers 404 or
   410 for, or a `go.mod` Go refuses to read is a failed install the
   candidate caused. Rejected: a module
   path's host as its authority (it names the VCS origin `direct` clones
   from, not where a pinned build fetches); keeping the `direct` fallback (a
   module the proxy does not serve would come from a host the set never
   declared); an operator-configured proxy, or several (no project needs
   one yet); requiring every zip hash in `go.sum` (a tidy `go.sum` omits it
   for a module that provides no packages, and Go verifies each download
   anyway).

(Owner's work contract on #2337, 2026-10-27;
[decision note](../../devlog/2026-10-27-1627-go-module-gate.md).)

## Revision 103 ("Pin Each Task to One Subscription"):

1. **The router picks a subscription only for a new task, and every role of
   that task stays on it.** At the first admission of a task's first
   task-line role with no operator line, the router picks one usage pool and
   writes a line for every task-line role without an operator line (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), routing policy). A quota failure parks the task under a visible hold
   naming the window's reset, with no card, and the role's next attempt is
   admitted on the same line at the reset (Section [4](../plan.md#4-the-attention-model)). Only the operator
   moves a parked task, as a recorded handoff, with the alternate-agent card
   (which re-pins every router-sourced line) or a task-line change; with no
   known reset the ordinary quota card is raised. When every pool is
   exhausted at a task's first admission, it parks until the earliest
   reset. A later role whose
   model window on the pinned pool is exhausted parks the same way. A
   lineup's per-failure-class switch no longer applies to a quota failure.
   Priority with fallback stays as the only routing mode, for new tasks.
   The aim is to stay close to Anthropic's terms: the Consumer Terms forbid
   "bypassing any of our systems or protective measures", and Claude Code's
   legal page says advertised Pro and Max limits "assume ordinary,
   individual usage". Whether drain-first selection across subscriptions is
   permitted stays an operating risk (Section [14](../plan.md#14-risks)). Rejected: revision
   99's automatic failover to another subscription mid-task, the riskiest
   reading of those terms; choosing per role, which would let review run on
   one subscription after implementation used up the other; keeping the
   percentage split and round robin, which spread load to stretch capacity
   across plans; and an account manager outside Freeside, which would make
   the same selection and leave the terms question where it is.
2. **`subscription_injected` and `api_key_isolated` are held, and nothing
   schedules them.** Their design text stays in Sections [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency) and [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   marked as held; lifting the hold is a later revision. #2175, #2173, and
   #2174 stay open and deferred. Hosts the owner does not physically hold,
   and host-run writers on either Mac, keep waiting; they never fall back to
   copying the token. The mode is off the near-term map, adds little yet,
   and adds work and complexity. With a subscription token, Anthropic would
   also see the daemon's TLS and HTTP client sending Claude Code's requests,
   close to the Usage Policy's bar on services that "route requests through
   consumer subscriptions or misrepresent the product or client being used".
   Rejected: keeping injection in Phase 2 with a fiat pull-forward (revision
   95), and keeping `api_key_isolated` scheduled alone, since it reuses the
   same proxy path.

(Owner decision of 2026-10-28 on #2416;
[decision note](../../devlog/2026-10-28-1154-pin-tasks-hold-injection.md).)

## Revision 104 ("Neutral Grounds"):

1. **Both appearances move to neutral grounds so the accent is the only warm
   thing on screen.** Freeside's ground becomes Overcast and Straylight's
   becomes Dead Channel (Section [15](../plan.md#15-naming-and-references)); the two appearance names, the
   identity accents, the mark, and the palette grammar are unchanged, and the
   contrast-safe working cuts retune to the new grounds. Rejected: Soot,
   Lacquer, Daylight, Plaster, and Bone, which either kept the warmth or left
   the card and pane as one white panel.

(Owner decision of 2026-10-30 on #2433;
[decision note](../../devlog/2026-10-30-1229-neutral-grounds.md).)

## Revision 105 ("Count the VM"):

1. **A launch reserves its declared memory plus one per-VM overhead.** A ward
   stage launch or verification job reserves its declared size plus the
   overhead of the VM its containers run in, on the instance budget and on an
   execution host's budget alike, and every never-fits check and the runner's
   fail-closed refusal compare that sum with the budget, naming both parts
   (Sections [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Machine Capacity, and [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Placement). On Apple
   container 1.1.0 a VM that has run a build costs the host 137 to 155 MiB
   above its declared size and keeps it until delete
   ([ward density spike](../spikes/ward-density.md)), so reserving the
   declared size alone undercounts every launch: half of a 32 GiB host fits
   seven 2048 MiB writers, not eight. One overhead per launch is enough
   because a launch's helpers and a job's command containers each run alone,
   never beside another container VM. Rejected: reserving declared size
   alone, which undercounts; reserving recorded peak, which overcommits
   because freed guest memory isn't returned; and one overhead per container,
   which would reserve for VMs that never run at once.
2. **The overhead is a fixed control-plane policy value per runtime.** Policy
   records it with the runtime version it was measured on: 256 MiB for Apple
   container 1.1.0. Another runtime or version records its own before it runs
   launches under a budget; a host without one is eligible for no launch.
   Rejected: measuring it per runtime at conformance
   time, because conformance probes boot idle VMs, which can't show the
   overhead a build brings without a build-sized workload, and a reading on a
   loaded host would make admission depend on noise. Recorded peak memory per
   launch, and the concurrent density measurement (#2187), are the evidence
   for revising the value.

(Owner's work contract on #2188, 2026-11-02;
[decision note](../../devlog/2026-11-02-1210-vm-overhead-reservation.md).)

## Revision 106 ("Spend Where It Counts"):

1. **A triager chooses each task's specifier tier.** The specifier's lineup
   line may carry escalated lines, each pairing a specifier agent with a
   counterpart on its enrollment and adapter with a larger model or effort,
   and a new wardless role, the triager, chooses the tier once per task
   before the specifier's first admission (Section [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry), Specifier Triage). Its criteria live
   in its prompt; the deployment's default escalates large contract changes,
   plan or architecture changes, and complex UI work. An escalation is a
   triage-sourced task line that admission re-checks, the router picks an
   escalated task's pool by the counterparts' windows, and an operator line
   always wins.
   Rejected: one model for every specification, which spends the larger
   model on routine work or gives complex work the smaller one; and
   self-escalation by the specifier, which pays for two specifications of
   every complex task.
2. **A bounded choice may pick between two agents one lineup line offers.**
   Section [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry)'s bounded choice said no answer ever picks the agent
   that runs anything. It now says no answer picks the vendor, adapter,
   credential, or usage pool, and an answer picks an agent only between the
   two an operator's lineup line offers for the purpose. Cross-vendor driver
   selection stays unchoosable.
3. **Issue content may steer the tier, and a failure escalates.** The triager
   reads untrusted issue text, so an issue written to look complex can spend
   the escalated model's allowance on its own specification; that is the
   whole worst case, and the operator accepts it. A failed or invalid call
   escalates rather than putting a complex specification on the smaller
   model.
4. **Specifier triage joins wave 9.** The contract unit and the triage call
   are scheduled in wave 9 beside the router and the alternate-agent card
   they extend (Section [11](../plan.md#11-roadmap-build-order-and-coordination)). The exit proof is unchanged: each unit's own
   acceptance proves it, and the wave's chain doesn't grow.

(Owner decision of 2026-11-03;
[decision note](../../devlog/2026-11-03-1039-specifier-triage.md).)

## Revision 107 ("Drain the Soonest Reset"):

1. **The router drains the subscription that resets soonest.** At a new
   task's first admission it takes, among the pools of the role's ordered
   agents whose window for the model isn't marked exhausted, the one whose
   weekly window resets soonest, so the allowance that expires first is
   spent first (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), routing policy). Pinning, parking, and the
   once-per-task choice stay as revision 103 set them. An escalated task
   ranks the specifier's counterparts the same way, in place of revision
   106's walk of the policy order. This is what the
   owner asked for on 2026-10-26 and 2026-10-28 ("prefer the eligible
   account whose weekly allowance resets soonest"); revision 103 recorded
   it as a fixed priority order, which drains the right subscription only
   if someone reorders it at every reset. Rejected: keeping the fixed order
   for that reason.
2. **The operator may name one drain-first account, ahead of reset order.**
   It is a usage pool named in the routing policy, so setting or clearing it
   is a new revision the router's lines cite. It takes every new task it
   can; when its window is marked exhausted, the router passes it over
   like any other pool. Rejected:
   overrides on task lines only, because the owner asked for an
   account-wide choice, and a task line moves one task.
3. **Where no weekly reset is known, the policy's order decides.** Pools
   with a known reset rank first, soonest first, then the rest in the
   policy's order, so the router works before a weekly reset is observable
   under the setup token (#2389) and drains by reset once it is. The
   policy keeps its per-role orders: they are the only record of which
   agent covers a role on another subscription. Rejected: retiring the
   routing policy record, which would leave the router no candidates, and
   falling back to the lineup, which can't pass over a marked pool.

(Owner decision of 2026-11-03 on #2393;
[decision note](../../devlog/2026-11-03-1111-drain-soonest-reset.md).)

## Revision 108 ("An Agentic Development Environment"):

1. **Freeside's category line becomes "an agentic development environment".**
   A person using Freeside directs coding agents, approves specifications,
   and judges results rather than editing code, and Freeside's app is where
   that happens, so the product is the environment they develop in (Sections [1](../plan.md#1-what-freeside-is)
   and [15](../plan.md#15-naming-and-references)). "Control plane" stays the daemon's architectural term and is
   never the category. Freeside adopts the agentic development environment
   (ADE) category and differs inside it: the environment keeps working while
   you're away, and work counts as ready only on evidence, not on your
   watching it. This replaces revision 10's category line, "an agent control
   plane", which names the architecture rather than the product and stopped
   differentiating once other tools used the same phrase. Rejected: keeping
   "agent control plane", for those reasons; and coining a term such as
   "agent supervisor" or "Agent Management Interface", which nobody searches
   for, and whose acronym AMI already means Amazon Machine Image.

(Owner decision of 2026-11-03 on #2507;
[decision note](../../devlog/2026-11-03-1042-agentic-development-environment.md).)

## Revision 109 ("Commitments in the Plan, Mechanism at Its Point of Use"):

1. **The plan holds what Freeside commits to; mechanism lives where it is
   used.** A sentence belongs in the plan only if changing it would change
   what Freeside commits to, not only how it does it. Purpose, goals,
   principles, safety invariants and trust boundaries, authority, component
   responsibilities, interface shapes that bind several components, roadmap,
   risks, and this log stay. Record fields, hold reasons, error types, reader
   lists, test names, and per-unit acceptance move to package documentation,
   component READMEs, issue contracts, and decision notes. Moving mechanism
   out while the commitment stays is a wording change, and the moved text
   lands at its destination in the same change unless it is already there;
   "acceptance criteria" in AGENTS.md's materiality list means plan-level
   criteria such as phase exits. A section past roughly 150 lines prompts a review
   question about its mechanism, not a limit. Section [9](../plan.md#9-comprehension) states the rule and AGENTS.md (Document Gating)
   carries the full lists. Rejected: leaving the plan as is, because routine
   implementation keeps churning it (PR #2496 changed it only to name a
   record's second reader); and splitting it into many files with no content
   rule, which spreads the same churn across more places.

(Owner decision of 2026-11-03 on #2520;
[decision note](../../devlog/2026-11-03-1441-plan-content-rule.md).)

## Revision 110 ("Verify at Handoff, Not on a Base Move"):

1. **Freeside verifies a pull request at handoff and again whenever its
   head changes, never because the target branch moved.** Handoff is
   publication, first or successor. At handoff the daemon checks the
   unchanged head against the target tip current then: when the tip differs
   from the base the head's proofs name, it verifies the prospective merge of the
   head into that tip, records the tip and merge, and publishes; review is
   not rerun. A conflict, textual or a failed verification of the merge, is
   resolved before handoff by a remediation at the current tip, whose new
   head is verified and reviewed again; until that remediation exists, a
   conflict ends the run with `publish_blocked`. A changed head after
   handoff is verified, reviewed, and handed off again. A base advance alone
   reruns no check or review and re-enters no run, and nothing in Freeside
   checks the PR against the latest target branch between handoff and merge:
   only the merge-time checks the target repository enforces cover that, and
   Freeside neither requires nor verifies them, until Freeside has a landing
   step (Sections [6](../plan.md#6-verification) and [7](../plan.md#7-review-policy)). The Section [5.16](../plan.md#516-the-durable-scheduler) base-advance staleness watch and the
   base-freshness fact go; the ready card shows the tip its handoff checked.
   This overturns revision 89's pre-publication base-advance re-entry (#2058),
   the successor base-advance re-entry (#2111), and the base-advance half of
   #502's readiness re-entry; the head-change half stays. Rejected: auditing
   at handoff without verifying the merge, because the owner's rule says
   verify at handoff; re-reviewing the merge at handoff, because review
   covers the head and the merge adds nothing Freeside wrote; and keeping
   the watch as information, which would mark every ready card stale after
   each merge to the target branch, against Section [3.2](../plan.md#32-the-interruption-budget)'s interruption budget.

(Owner decision of 2026-11-04 on #2629;
[decision note](../../devlog/2026-11-05-0951-verify-at-handoff-not-on-base-advance.md).)

## Revision 111 ("Select by Enrollment, Model, and Effort"):

1. **An agent selection is the tuple `{enrollment, model, effort}`, chosen
   ad hoc by an authenticated operator, in place of the named agent
   document.** Models and their per-model effort levels are discovered from
   each enrollment's harness and stored as daemon records; the fixed effort
   vocabulary becomes the levels each model reports. The committed tree keeps
   what is authority: an adapter pin per client kind, each route's terms
   basis, and an optional allow or deny list over discovered models. Offers
   as authored fragments go away, and with them `identity_stability` and
   `not_after`: a contradicting observation still fails the attempt, and a
   model the harness stops reporting is withdrawn from new selection.
   Admission still canonicalizes and hashes the resolved tuple (enrollment
   id, model id, effort level, and the adapter pin), so run records and the
   comparison keys of shadow and wardless roles keep a digest. The lineup
   stays in the tree and names each role's default tuple, resolved at
   admission; review independence derives lineage from the enrollment's
   client kind and the model; the routing policy orders enrollments per role
   and keeps the lineup's model and effort, so it no longer puts a different
   model on each pool (Sections [4](../plan.md#4-the-attention-model), [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry), and [7](../plan.md#7-review-policy)). Only an operator chooses the
   enrollment; intake still sets nothing. This overturns revision 39's "one
   atomic agent document over per-axis policy keys", whose premise, that a
   reviewed document per combination would be cheap, did not hold: each new
   combination cost an offer, an agent, two lock entries, a lineup line, a
   commit, and a restart. Rejected: keeping offers as a hand-maintained
   model allowlist, which keeps that friction; and fetching a model manifest
   from a remote branch at runtime, as T3 Code does, which would be an
   unreviewed remote input to a control-plane decision.

(Owner decision of 2026-11-04 on #2593;
[decision note](../../devlog/2026-11-05-1035-select-by-enrollment-model-effort.md).)

## Revision 112 ("A Reading Order on the Ready Card"):

1. **The `ready_for_final_review` card carries an optional review guide
   after the change summary and before the verification verdicts.** The
   guide is an ordered list of stops: the places in the change where the
   operator's judgment matters, each pointing at the code it concerns, so
   the operator reads the PR in the order the change is understood instead
   of file by file. It rides the summary layer, so a card still presents at
   most four layers, and the verdicts still precede the actions (Section [9](../plan.md#9-comprehension)).
   The shape follows T3 Code's pull-request review guide. Rejected: a
   daemon-generated diff summary, which can say what changed but not where
   judgment matters.
2. **The guide's prose is a labeled claim, and its excerpt text is a daemon
   fact.** The implementer or remediator writes the guide as reserved,
   launcher-declared evidence in its own handoff; it never enters
   `evidence_snapshot` (Section [5.15](../plan.md#515-evidence-and-images) rule 2). The agent supplies a location and a
   caption, never code text; the daemon reads the lines from the imported
   commit or its base, and an excerpt it cannot read renders as unresolved,
   never as agent-supplied code. Rejected: free Markdown inside the summary
   claim, which would let agent-quoted code pass as the change's real code;
   and T3's separate generator agent in a temporary checkout, because the
   implementer's own handoff gives provenance and head binding for free.
3. **A guide is bound to the head it was written against.** A head change
   already supersedes the ready item, so a re-entered or remediated
   candidate brings its own guide or none. Rejected: keeping a stale guide
   across heads, which would point the operator at code the PR no longer
   holds.
4. **A missing guide never blocks a ready item; a malformed one fails the
   import closed** as invalid evidence, while a well-formed excerpt the
   daemon declines to read renders as unresolved.
5. **Non-Goal 1 holds.** The guide orders a reading and points into the PR.
   It adds no inline comments, no per-stop resolution, and no verdict; review
   and merging stay on GitHub. This extends revision 78's rule that View PR
   is navigation and never resolves the item.

(Owner decision of 2026-11-07 on #2738;
[decision note](../../devlog/2026-11-07-1021-review-guide-on-ready-card.md).)

## Revision 113 ("Freeside Manages Its Whole Repository"):

1. **Freeside is onboarded for every path but `images/`, `app/` included.**
   The project image verifies the Linux-clean checks and the macOS
   verification executor the Apple-only ones, both networkless; `images/`
   stays out because the agent bases stay operator-built, and control-plane
   paths stay operator-authored as before (Sections [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes) and [11](../plan.md#11-roadmap-build-order-and-coordination)). This
   overturns revision 92 item 2 (`daemon/` first, then `api/`, `scripts/`,
   and `docs/`, with `app/` out until a macOS execution class exists) and
   revision 99 item 6 (Freeside's `daemon/` onboarding as wave 9's exit
   proof). The assumption that changed: that a task's edit set stays inside
   one directory. The seams cut through ordinary units: a Tier A daemon
   change edits `AGENTS.md`, a daemon change with a client-visible effect
   edits `app/`, and any API schema change needs the generated client in
   `app/`. Partial onboarding therefore made the owner judge each task's edit
   set before handing it over, which is the interruption Freeside exists to
   remove. Rejected: keeping partial onboarding as the steady state.
2. **The work runs on the ad hoc tracker #2873, starts by fiat, and does
   not gate the 1B.1 exit.** Wave 9's exit proof runs on a managed
   repository's issue, gh-imgup until Freeside is onboarded, and Freeside's
   own run moves to #2873. Rejected: adding the units to wave 9, which would
   hold the 1B.1 exit evaluation for a long serial chain of mostly Tier A
   units; and a new wave 10 reusing the folded row, a numbered wave for one
   feature.
3. **Recipe commands name their room, and one image may carry more than one
   toolchain.** One trusted recipe verifies a repository whose checks span
   the project image and the executor, and Freeside's image carries Go and
   Swift. Revision 96's executor design stands: the four confinements,
   pooled slots, and in-process placement on the daemon host, which needs
   nothing from the execution-hosts tracker (#2161). Its order of work is
   replaced by #2873's units, and its module-split step is done (#2182).

(Owner decision of 2026-11-08, in chat, on #2874;
[decision note](../../devlog/2026-11-08-1223-whole-repository-self-management.md).)

## Revision 114 ("The Default Policy Closes the Source Issue"):

1. **Under the default policy, a closable source issue closes without model
   judgment.** With `gates.source_issue_closure` absent or false, the daemon
   sets the closure proposal's `resolves` flag itself and never asks the
   publication-author propose site; the policy actor approves it, and the
   publisher writes `Closes` for a verified or a recommended source alike
   (Sections [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts), [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry), and [5.15](../plan.md#515-evidence-and-images)). The key set to
   true keeps the human gate unchanged: the site proposes the flag, the
   `effect_proposal` card opens, and the pull request stays a draft with
   `Refs` until a person decides. This overturns revision 68's default, under
   which the site's flag decided between `Closes` and `Refs`. The assumption
   that changed: that the model's judgment was worth the friction. A site that
   answered no, or failed and fell back, left a resolved issue open after the
   merge with nothing on the ready card saying so (#3023). Accepted: a pull
   request that only partly addresses its issue closes it on merge, with the
   `Closes` line in the body for the merging person to see. Rejected: storing
   and showing the model's reason, which explains the friction instead of
   removing it.

(Owner decision of 2026-11-10 on #3023;
[decision note](../../devlog/2026-11-10-1818-default-policy-closes-source-issue.md).)

## Revision 115 ("Pull Request Bodies a Reviewer Can Read"):

1. **The PR body no longer carries the disposition history.** The owner
   directed on 2026-11-10, after the Wave 9 exit run's gh-imgup#147, that a
   published body read like Freeside's own pull requests. This revises the
   Section [7](../plan.md#7-review-policy) condition that the PR carry the disposition
   history so the merged PR explains itself forensically on the forge (#525).
   The condition that changed: forensic reconstruction from the forge. The
   store, the run timeline, and the clients' structured dispositions already
   hold that record, the publication intent still binds the history's
   canonical rendering by digest, and a target repository's reviewer doesn't
   use its digests and invocation ids. Rejected: keeping the history in a
   collapsed section, which keeps the noise in the body source and the
   budget.
2. **Verification says what Freeside ran and what review concluded.** One
   bullet per command Freeside ran at the head, one for the independent
   review's outcome, each declined or deferred finding with its recorded
   reason as a labeled claim, and one line saying Freeside ran only those
   checks and the rest is the author's account. The section changes in place
   for every record, since publisher sections were never frozen by recipe
   (Section [5.15](../plan.md#515-evidence-and-images)). Rejected: a `Not run:` bullet
   per claimed check, which the daemon can't write because it keeps no
   structured record of what an agent claimed.
3. **Authored prose ends with its author's last section.** Recipes
   `freeside.client-publication/v3` and `freeside.intake-publication/v2` drop
   the producer line, evidence list and artifact digest; the digest stays on
   the stored authoring artifact, and the Verification line keeps the prose
   labeled as a claim. Stored v1, v2 and intake v1 records keep their frozen
   rendering.

(Owner decision of 2026-11-10 on #3022;
[decision note](../../devlog/2026-11-10-1757-readable-pr-bodies.md).)

## Revision 116 ("Graceful Updates, Restart Re-Runs, and Version Skew"):

1. **An update drains first, and the drain is the one state a start lifts.**
   The daemon keeps accepting submissions, starts no new launch, and lets
   running launches finish; the operator may force the update, which cancels
   them (Section [5.2](../plan.md#52-the-daemon-and-its-supervisor)). The drain lifts
   by itself when a different build starts, a restart of the same build keeps
   it, and an abandoned or undone update ends its own. This adds one exception to revision 20's rule that a restart
   never reopens unattended admission; the rule stands for the operator stop
   and for every system stop. The condition that changed: Freeside is about
   to develop Freeside (tracker #2873), so the daemon is updated many times a
   day while runs are in flight.
2. **An invocation lost to a restart or a forced update re-runs without the
   operator.** Re-runs count against a durable limit across restarts,
   forced-update cancellations don't count, and repeated restarts hold every
   launch behind one item, a system stop no restart lifts (Sections [5.2](../plan.md#52-the-daemon-and-its-supervisor)
   and [5.9](../plan.md#59-durability-effectively-once)). This amends revision 94 item
   4's rejection of automatic failover to say what stays rejected: a second
   writer started while the first may still be alive. A re-run starts only
   after the loss is proven. A launch lost on a runner host keeps revision
   94's rule. Rejected: salvaging a lost invocation's partial workspace or
   resuming its agent session.
3. **An update is provisional until the new build reopens.** A new build is
   checked against a copy of the database before the drain, and the previous
   bundle and database come back if the updated daemon fails to start
   (Section [10](../plan.md#10-operations-and-onboarding), Environments). No downgrade
   exists, as before: this undoes only an update that never reopened.
   Rejected: soaking builds on the `dev` install, which never holds
   production publication credentials.
4. **App and daemon no longer need the same build.** Responses tolerate
   additions, the daemon advertises the features it serves, and an app
   refuses only below a compatibility floor that moves when a change breaks
   older apps; the daemon never refuses on version (Section
   [5.14](../plan.md#514-client-synchronization-and-conversations)). This replaces
   strict response decoding, under which any contract difference could fail
   every sync read, so that app and daemon had to match in practice. It
   overturns revision 57's non-goals of version tolerance and per-feature
   gating; revision 57's digest stays as the diagnosis, and command decoding
   stays strict.
5. **Every build reads what earlier builds stored.** The reverse isn't
   promised, and a format that must change is migrated without dropping the
   old reader (Section [5.9](../plan.md#59-durability-effectively-once)). This answers
   #854's gating question: yes.
6. **Runner hosts need the control plane's runner protocol version, not its
   build.** A drain covers every host, a host on another version is awaiting
   update, and a runner host installs the control plane's build when idle
   (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Execution Hosts). This overturns two rules revision 94 set there: the same
   build on every host, and a runner whose build the control plane's protocol
   version does not accept treated as unreachable until upgraded. Rejected: updating runners before the control plane with
   two-version protocol tolerance.
7. **The installer drains through the daemon before it swaps.** Revision 69's
   installer path and revision 85's lifecycle command stay the two sanctioned
   paths, and scripts and agents still never stop, unload, or re-register
   `ai.freeside.daemon`. Deferred: automatic updates of the primary daemon,
   and a separate process for the ward runtime and proxy on the daemon host,
   which revision 94 rejected weighing isolation and not independent
   lifetimes; it is revisited when the live proof (#3111) reports drain waits
   and re-runs per update.

Nothing in this revision is built yet: tracker #3113 carries the work, and
#3112 on tracker #2161 carries the runner hosts.

(Owner decisions of 2026-11-11, in chat, on #3102;
[decision note](../../devlog/2026-11-11-1630-graceful-updates-and-version-skew.md).)

## Revision 117 ("The Daemon Names Its Features to Any Caller"):

1. **`/health` lists the features the daemon's build serves, so an unpaired
   caller learns them.** This narrows Section
   [5.2](../plan.md#52-the-daemon-and-its-supervisor)'s rule that the route tells an
   unpaired caller nothing beyond liveness, the contract digest, the
   version, and the start time. The names describe the build, as the
   version already does, and reveal no state. `/health` is the read the
   app already makes to diagnose a skew, and revision 116's feature
   advertisement needs a read the app can make each sync round; an
   authenticated feature route would add a second read per round for
   names the version already implies.

(Owner decision of 2026-11-11 on #1266, a planning default not vetoed;
[decision note](../../devlog/2026-11-11-1640-additive-contract-tolerance.md).)

## Revision 118 ("A Profile May Publish Workflow Edits; a Merge Reviews Them; Freeside Protects No Path"):

1. **A trust profile may mark automation-control advisory.** Under
   `candidate_automation_changes: advisory`, a candidate edit to
   `.github/workflows/**` or any other automation-control path publishes,
   surfaced as an advisory finding the way a reviewer-instruction edit is
   (Section [5.5](../plan.md#55-the-ci-trust-boundary)). `block` stays the default,
   detection stays a widen-only minimum, and only profile review sets the
   value. The owner accepts that the candidate's workflow runs in CI before
   review, with whatever authority the repository's settings give a
   pull-request job. Rejected: keeping the block and editing workflows by
   hand, and a hold that waits for approval before publishing. This
   overturns revision 7 item 1's universal block.
2. **Under such a profile, the owner's merge reviews the workflow change it
   carried.** The daemon accepts the default branch's new workflow files
   with no profile review only when a merged, surfaced Freeside pull
   request explains every difference unchanged, nothing else the audit
   records moved, the audit stays inside every limit, and no workflow's
   token could have made the merge. Everything else stays drift
   and fails closed, and acceptance leaves the profile's digest, and so
   every run in flight, alone. The owner accepts that whoever may merge can
   accept a workflow change, that accepted changes add up without a fresh
   review of the whole surface, and that workflow scripts and remote
   actions on mutable refs stay unpinned. Rejected: a profile review after
   every merged workflow edit, which is a pause beyond the pull request;
   accepting any new digest unchecked, which also accepts a direct push;
   and pinning repository settings instead of workflow content, which
   misses privileged jobs on other triggers.
3. **Repository-specific protection is a profile-review choice, and
   Freeside's profile protects none** (Sections
   [3.1](../plan.md#31-autonomy-inside-the-boundary), [5.8](../plan.md#58-control-plane-trust),
   and [11](../plan.md#11-roadmap-build-order-and-coordination)). A protected path
   still blocks with no per-run waiver. A Freeside candidate that edits a
   check script is graded by its own edit, and the plan's materiality gate
   rests on the owner's review of the pull request. This overturns the
   "control-plane paths stay operator-authored" sentence of revisions 92
   and 113 and narrows revision 42's "every other control-plane category
   stays blocking and non-waivable".
4. **Every registration requests `workflows: write`, and the publication
   token carries it only under `advisory`** (Sections
   [5.5](../plan.md#55-the-ci-trust-boundary) and
   [10](../plan.md#10-operations-and-onboarding)). GitHub refuses a workflow push
   without it, and only the daemon's publication path holds it.

Nothing in this revision is built yet: #3125 builds the option and the
token, on tracker #3132; #3123 drops Freeside's protected paths, on tracker
#2873; and #3140, not yet scheduled, builds the acceptance of merged
workflow changes and the advisory's job list.

(Owner decisions of 2026-11-11 on #3132 and #3123, and of 2026-11-12, in
chat, on #3124;
[decision note](../../devlog/2026-11-12-0840-advisory-automation-control.md).)

## Revision 119 ("The Specification Comment Posts Early, Edits in Place, and Claims the Issue"):

1. **The specification comment posts when the daemon accepts and screens a
   bound task's specification, under either `gates.spec_approval` setting**
   (Sections [1](../plan.md#1-what-freeside-is),
   [5.11](../plan.md#511-github-integration-reconciliation-plus-intake), and
   [14](../plan.md#14-risks)). Screened agent text now reaches a public issue before a
   person reads it, and with the gate off a person may never read it first.
   This reverses revision 66's approval trigger and its "no comment when the
   gate is off". The subsection is renamed The Specification Comment.
2. **One comment per task, edited in place** (Sections
   [5.5](../plan.md#55-the-ci-trust-boundary) and
   [5.11](../plan.md#511-github-integration-reconciliation-plus-intake)). A revised
   specification, an approval, and the release each replace the comment's
   text, addressed by the comment ID the daemon stored from its own create
   and re-checked as App-authored on the target issue before each edit. The
   frame states the comment's state, a refused revision shows the frame
   alone, and a deleted comment is never re-created. The narrowed token now
   also edits that one comment, and each edit is another `issue_comment`
   event. This reverses revision 66's append-only successor comments.
3. **The comment is the unit's work claim** (Section
   [5.11](../plan.md#511-github-integration-reconciliation-plus-intake) and
   `docs/coordination.md`, Claiming). Its `Claim:` line names the task, not a
   branch, because the publication branch doesn't exist until a candidate is
   ready. It has no lease, and the daemon releases it by an edit when the
   task ends with no open pull request of its own; cancellation never fences
   that edit. A daemon claim wins over any hand-run claim on the unit. A
   claim, release, or reservation marker counts from the repository's owner,
   members, and collaborators, and the project's own Freeside App's marker
   counts as its task claim only, which settles #1738's question.
4. **The specification comment is not an implementation plan**
   (`docs/coordination.md`, Stages). A `Handle` session reads it as context.

Nothing in this revision is built yet: #1433 through #1439 build the
comment, and #1738 teaches `trackercollect` the claimant rule and the daemon
claim.

(Owner direction of 2026-11-11 on #3132, with the settled items decided in
review of #3128's pull request;
[decision note](../../devlog/2026-11-12-1014-spec-comment-edit-in-place.md).)

## Revision 120 ("Tasks May Edit the Image Definitions; the Operator Still Builds Them"):

1. **Freeside manages `images/`, and the agent bases stay operator-built**
   (Sections [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes)
   and [11](../plan.md#11-roadmap-build-order-and-coordination)). A task may edit the
   agent-base and exporter definitions under `images/`, and the edit
   publishes with no finding, like any unprotected path. Nothing in
   Freeside builds or adopts an image from that source: the operator
   builds, probes, and re-pins an image after the change merges until
   agent-base upkeep (#2338) admits a base itself, and no task builds or
   adopts the image it runs in. The recipe checks an image change only
   through the daemon tests that read the agent bases' CLI pins and the
   Claude base's managed settings. The owner accepts
   that the pull request's review is the only check on an image edit
   before the operator's build. Rejected: keeping `images/` hand-run, which
   leaves a kind of development outside Freeside. This overturns revision
   113 item 1's `images/` exclusion. What changed is the owner's rule that
   every kind of development done by hand goes through Freeside; the
   exclusion's reason, that the bases need the network to build and sit on
   the trust boundary, holds for building them, which stays the
   operator's, not for editing their source.

(Owner decision of 2026-11-11 on #3132;
[decision note](../../devlog/2026-11-12-1006-images-in-deputy-scope.md).)

## Revision 121 ("Effects Are Autonomous by Default; Follow-Up Filing Needs No Card"):

1. **Where an effect has an autonomous path and a human-decision path, the
   autonomous path is the default** (Section
   [3.2](../plan.md#32-the-interruption-budget)). Per-project policy turns the human
   gate on per effect with one `gates.<effect>` key, never one global
   switch. Absent or false is autonomous; a value that doesn't parse turns
   the gate on. An unmet precondition takes the human path with a notice
   naming it, caps stay on either path, and judgment items
   (`review_dispute`, `finding_adjudication`) are not gates. The stage gates
   `gates.spec_approval` and `gates.before_final_review` are not effects and
   keep their preset values, and a `task_proposal`'s start stays under the
   intake rules.
2. **Policy resolves in two layers over the built-in default** (Section
   [3.2](../plan.md#32-the-interruption-budget)): project, then general, with the
   winning layer recorded as each key's provenance. A key the Workflow
   settings pane exposes resolves from the stored layers only; caps are
   per-project defaults, not a budget shared across repositories.
3. **The workflow audit also enumerates `issues`-triggered workflows**
   (Section [5.5](../plan.md#55-the-ci-trust-boundary)), under the `issue_comment`
   set's acceptance, digest, recheck, and drift rules
   (`allow_issue_workflows`). "The issue-automation audit" means both sets,
   and a profile reviewed before this revision is reviewed again before it
   approves an autonomous filing or an `issue_comment` proposal.
4. **A follow-up filing dispatches without a card when
   `gates.follow_up_filing` resolves off and the `issues` audit is
   accepted** (Section [5.17](../plan.md#517-follow-up-issue-filing)). This reverses
   that section's rule that "every filing takes explicit per-proposal human
   approval, whatever the profile state", and drops the issue-event
   authority profile as a filing precondition. The assumption that changed:
   fan-out is held by ledger lineage at intake, the audit, the screen, and
   the caps, not by a person reading each proposal. The profile keeps its
   intake role, and every intake rule stands. Rejected: keeping the card for
   Freeside's own repository, which #3132's goal of no pause beyond the pull
   request rules out.
5. **`issue_comment` joins the effect registry** (Section
   [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry)):
   a comment on an issue the task is not bound to, targeting a
   daemon-enumerated handle, screened as the specification comment is, on
   the filer's intent ledger, gated by `gates.issue_comment` and, on either
   path, by the `issue_comment` audit, whose absence refuses it.
6. **A duplicate search precedes every filing** (Section
   [7](../plan.md#7-review-policy)): a judgment site of its own, not the finding
   adjudicator, because a site carries exactly one authority contract,
   chooses "new" or one listed open issue, and a duplicate yields a
   comment, not a filing.

Nothing in this revision is built yet: on tracker #3132, #3145 builds the
settings pane and the layers, #3146 the duplicate search, #3147 the
`issue_comment` kind, #3150 dispatch without a card, and #1435 the
`issue_comment` audit; no unit yet builds the `issues` audit.

(Owner decisions of 2026-11-12 on #3132;
[decision note](../../devlog/2026-11-12-1011-default-autonomous-effects.md).)

## Revision 122 ("A macOS Verification Job May Use Its Own Ports on the Host"):

1. **A macOS verification job may bind and connect at its slot's reserved
   ports on the host's own addresses, and nowhere else** (Sections
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency),
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), and
   [14](../plan.md#14-risks)). The sandbox can't tell loopback from the host's other
   addresses, so the allowance covers them all, over TCP or UDP. A slot's
   reserved ports are a small fixed set, disjoint from every other slot's,
   outside the ephemeral range, and never a port the daemon listens on. The
   probe still refutes every other port, the system resolver, and off-host
   reach, and checks before each job that nothing else listens on the
   reserved ports. The sandbox profile alone enforces the reservation; the
   packet filter stays the second layer for off-host traffic only, because
   whether it sees loopback depends on rules other software loads. The plan
   names two new residuals: a host process that binds a reserved port
   during a job is reachable from it, and a job's listener also accepts
   connections on the host's other addresses, with off-host ones resting on
   the packet filter alone, unprobed. This lets the convergence pass run
   in Freeside's verification and narrows revision 96's "denies every
   network operation". Rejected: leaving the convergence pass outside
   Freeside's verification, so a pull request Freeside verified could
   still fail `required`; allowing all of loopback, which reaches the
   daemon's API and every host service; and a packet-filter loopback rule
   as a second layer, which the conformance pass cannot prove on a host
   whose packet filter skips loopback.

Nothing in this revision is built yet: #3155 builds it.

(Owner decision of 2026-11-12 on #3121;
[decision note](../../devlog/2026-11-12-1107-macos-job-loopback-ports.md).)

## Revision 123 ("A Follow-Up Filing May Carry an Authored Kind Label"):

1. **A follow-up filing may carry one `kind:*` label the authoring site
   chose from a fixed enum** (Section
   [5.17](../plan.md#517-follow-up-issue-filing)). The finding adjudicator's
   follow-up authoring site drafts the work-unit form's fields and names a
   kind, feature, fix, or chore; a fixed table in code maps it to its label,
   and the gate re-derives the whole label set from policy and the stored
   kind on admission and on every read. A value outside the enum is refused,
   and a filing with no authored kind carries no kind label. This narrows
   that section's "labels ... never from proposal text". `kind:contract` is
   outside the enum, because a contract unit invokes contract review and
   the planner assigns it. Rejected: leaving every authored filing
   unlabeled, which leaves the planner to classify each one by hand; and
   letting the model name any label, which lets proposal text choose
   policy.

(Owner decision of 2026-11-12 on #3132, recorded in #3148's contract;
[decision note](../../devlog/2026-11-13-1119-follow-up-filing-author.md).)

## Revision 124 ("An Over-Long Review Guide Is Trimmed, Not Refused"):

1. **A review guide over a size bound is trimmed to the bound and recorded
   on the ready item, never refused** (Section
   [9](../plan.md#9-comprehension), Summary Provenance). The daemon keeps the first
   stops, excerpts, questions, and lines up to their bounds and cuts an
   over-long string to fit; the ready item records each cut so the card
   says the guide was trimmed. A guide file too large to read is left out,
   and the item records that. Credential screening still reads the guide
   as written, so it covers what a trim cuts, and reads a guide left out as
   it reads any other evidence. Every other fault, a malformed shape, an
   unreadable range, an over-long path, or a bad declaration, still fails
   the import closed, and the failure now names invalid evidence as its
   cause instead of unknown. This narrows revision
   112's "a malformed one is invalid evidence": exceeding a size bound no
   longer counts as malformed. It follows the #2753 exit run, whose
   finished change was discarded because one excerpt ran 116 lines against
   an 80-line bound. Rejected: keeping the fail-closed rule, which spends a
   whole run on a cosmetic overrun of an optional card section; trimming
   without a record, which would show the operator a guide that differs
   from what the agent wrote without saying so; and dropping the whole
   guide on any overrun, which discards a guide that is useful once
   trimmed.

(Owner decision of 2026-11-13 on #3180;
[decision note](../../devlog/2026-11-13-0957-review-guide-caps-trim.md).)

## Revision 125 ("One Supervised Daemon Runs Every Project"):

1. **One daemon executes** (Section [10](../plan.md#10-operations-and-onboarding),
   Environments). The launchd-supervised `prod` daemon runs real work. It
   starts executing when its stored settings say so and its checks pass, and
   launchd keeps it running across updates and crashes.
2. **One daemon serves every onboarded project** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments). A project is a stored
   record, and adding one is onboarding, never a new state root or a second
   process. Phase 1A's one repository becomes a limit that Stage 2 lifts
   (Section [5.5](../plan.md#55-the-ci-trust-boundary)).
3. **Only shared resources bound throughput, never the project or the
   process** (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)).
   A task waits only for a resource limit the operator sets or for its own
   project's state. The limits are four: the memory budget, each usage
   pool's limits, the macOS verification executor's slots, and the image
   builder limit. No daemon-wide lane makes one task's long work wait behind
   another's, and no lock that tasks share is held across a network call.
4. **Settings live in the store, in three scopes** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments): instance, identity,
   and project. A task binds the settings revisions it was admitted under,
   and a later edit changes only later tasks, except that each gate still
   re-checks stored authority against current policy, so an edit to
   authority can stop an in-flight task at its next gate.
5. **The deputy is the attended run of an unreleased build** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments). The App authority
   never has two holders at once, and the daemon enforces that, where
   #2080's two start-time checks alone left a gap. Pausing `prod` before a
   deputy run is the operator's procedure, and a deputy refuses while `prod`
   reports that it is executing.

Four rules change with them. A busy Section
[5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry)
judgment site makes a call wait its turn instead of returning its fallback,
and how many calls it runs at once is a limit on the pool, starting at one,
in place of a fixed one. Every container the daemon starts on its own
reserves memory, and only a command the operator runs by hand stays outside
the budget. One builder per daemon becomes a builder limit in the instance
settings, starting at one (Section
[5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes)). And
`freesided execution pause` and `execution resume` are a use of the durable
operator stop, never the update drain, and a third sanctioned lifecycle path
(Section [5.2](../plan.md#52-the-daemon-and-its-supervisor)).

This narrows revision 71's rejection of running real work through `prod`'s
own store: its reason, that the harness isolates a run's database from
`prod` on purpose, still holds for an unreleased build and doesn't apply to
daily work. Rejected: a persistent deputy that serves many projects, which
duplicates `prod` and keeps the App authority on permanent loan; one deputy
per repository, which the App's single authority forbids and which splits
the memory and pool limits by hand; many projects before `prod` executes,
when the supervised launch is the smaller step; keeping #2080's two
start-time checks without a lock, whose gap an executing `prod` under
`KeepAlive` reaches on every restart; and importing the deputy roots' task
history, a Tier A data import for display only.

Nothing in this revision is built yet: tracker #3201 builds it in the three
stages of Section [11](../plan.md#11-roadmap-build-order-and-coordination)
([One Daemon for Every Project, in Three Stages](../plan.md#one-daemon-for-every-project-in-three-stages)), and
each passage names the stage that delivers it.

(Owner decision of 2026-11-13 on #3201;
[decision note](../../devlog/2026-11-14-1114-one-daemon-every-project.md).)

## Revision 126 ("The Work Status View Comes Forward"):

1. **The plan commits to a work status view now, not in Phase 3**
   (Section [8](../plan.md#8-observability-and-optimization-telemetry), which
   states what the view shows and that it decides nothing). Phase 3 had
   listed it as "WIP views" since revision 25, with no decisions-log entry
   of its own.
2. **Tracker #3231 delivers three outcomes, and its units start by fiat**
   (Section [11](../plan.md#11-roadmap-build-order-and-coordination),
   [Timeline Strips, Work Status, and Cause Counts](../plan.md#timeline-strips-work-status-and-cause-counts)):
   a time-scaled strip on the run timeline and the task page, the work
   status view, and a command that counts repeated causes on demand. All
   three read stored records and decide nothing.
3. **The daemon computes and serves each run's clocks** (Sections
   [5.1](../plan.md#51-overview) and [8](../plan.md#8-observability-and-optimization-telemetry)).
   It works out each run's active and elapsed clocks from the run's
   recorded history and serves them with the intervals behind them, each
   hold with its reason, so a client does no clock arithmetic. This
   replaces "the engine records" the clocks; nothing was built under the
   old wording, and the engine still records the rein-policy digest.

Rejected: a standalone long-waits view, because most long waits follow the
owner's workday, so the view would mostly show that; recurrence analysis
run by a model, because cause counts are a plain query over typed causes;
and compaction as a strip class, because the daemon records no compaction.
The initiative view and its dependency graph stay Phase 1B.2 work (#885).

Nothing in this revision is built yet: tracker #3231 builds it.

(Owner decision of 2026-11-16 on #3231;
[decision note](../../devlog/2026-11-16-0951-work-status-view-forward.md).)

## Revision 127 ("Ward Holds a Proof per Configuration"):

1. **A conformance declaration is per configuration** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes)). The ward
   backend yields one configuration per writer image and holds a proof for
   each image in use. Admission and its later re-checks judge an attempt
   by the newest record for the configuration its admission names, so
   proving, failing, or retiring one image's configuration never admits or
   refuses another's, and an attempt admitted on one image can start while
   ward proves another. An admitted attempt starts only while the daemon
   yields its admission's configuration. A configuration no attempt used
   since the previous scheduled pass is retired by a superseding record,
   which bounds how many proofs the scheduled pass renews.

This narrows "a failed pass records the failure and invalidates the
declaration": a failed pass now invalidates only its own configuration's
declaration. A fault the pass found that every image shares, such as a
broken egress path, closes the other configurations only at their next
scheduled re-proof or at a failed pre-job probe, not at once. Rejected:
keeping one proof per backend, which makes every project wait while ward
re-proves for another project's image and lets a writer image change hold
every in-flight attempt; and closing every configuration on any failed
pass, which turns one project's broken image into a stop for all of them.

(Planned in #3211's contract on tracker #3201 and handed to implementation
by the owner on 2026-11-16;
[decision note](../../devlog/2026-11-16-0920-ward-proof-per-configuration.md).)

## Revision 128 ("The Ready Card Shows the Run's Outcome List"):

1. **The ready card lists what the run did around its pull request**
   (Section [9](../plan.md#9-comprehension), the `ready_for_final_review` row).
   Below the actions, after the digested review history: each follow-up
   issue or issue comment the run filed, posted, or proposed and where it
   stands, a refused, capped, or uncertain one with its reason, and each
   finding the run declined or deferred with its reason, which renders as
   a labeled claim. The list reports and decides nothing: it carries no verdict,
   exception, or restriction on the merge, so it is not a
   [§9](../plan.md#9-comprehension) exception and takes no first-viewport space.

Rejected: leading the card with the list ahead of the actions, which would
spend the first viewport on history that doesn't bear on the merge
decision (revision 78).

(Owner decision of 2026-11-16 splitting #3149, applied as #3264;
[decision note](../../devlog/2026-11-16-1251-ready-card-outcome-list.md).)

## Revision 129 ("Exclude Ignored Hydration Output at Import"):

1. **Base-ignored additions leave the candidate under every profile**
   (Section [5.6](../plan.md#56-the-gauntlet-workspace-handoff-import-and-verification)). An addition
   the exact base ignores and doesn't track, at or beneath its path, is
   excluded whether or not it is in scope, and under specification imports
   too. Nested repositories, such as Swift package checkouts, qualify. For an
   excluded addition, the findings that describe content no commit will hold
   drop: scope, a withheld or unscanned blob, a per-file size, and the nested
   repository. A secret match on scanned content, protected-path and
   collision findings, and the total size still apply, and a handoff that
   must carry no change still refuses ignored output.

This revises revision 53, which excluded only new regular files out of
scope and kept specification imports and every other finding unchanged.
Project-image preparation (`swift package resolve`) leaves nested
repositories and oversized packs under an ignored `app/.build/`, which
failed a real specification import on a work unit whose scope covers
`app/**`. Rejected: hydrating outside the workspace, which needs a
per-toolchain cache location contract; and tolerating these findings in the
specification profile alone, which would leave the same debris blocking
publication.

(Owner decision of 2026-11-17 in the #2382 exit run, applied as #3319;
[decision note](../../devlog/2026-11-17-1015-ignored-hydration-output.md).)

## Revision 130 ("Recovery Refuses Old Stage Intent Shapes"):

1. **A stage intent the daemon no longer writes is refused at recovery**
   (Section [5.8](../plan.md#58-control-plane-trust)). An intent with a delivery
   mode other than the current one is refused and never reinterpreted as the
   current one; it no longer keeps argument delivery or its original handoff
   identity. The operator gets an attention item for it, and a new attempt
   still needs its own authorization.

This revises the delivery-mode paragraph, which kept historical intents on
argument delivery. Rejected: keeping the old readers, since no current writer
produces those shapes and prod started on a fresh database (#3265).

(Owner decision of 2026-11-16, applied as #3327;
[decision note](../../devlog/2026-11-17-2209-drop-old-stage-intent-shapes.md).)

## Revision 131 ("Exclude Ignored Symlinks at Import"):

1. **A base-ignored symlink addition leaves the candidate**
   (Section [5.6](../plan.md#56-the-gauntlet-workspace-handoff-import-and-verification)).
   A new symlink the exact base ignores and doesn't track at or beneath its
   path is excluded like an ignored regular file or nested repository, and
   its `non_regular_change` finding drops with it. Git judges it by its own
   name, and its target is never read. A symlink the base doesn't ignore, or
   one over tracked content, still blocks, and so do special files and
   unusual modes.

This extends revision 129, whose decision covered every base-ignored
addition but whose rule named only regular files and nested repositories.
SwiftPM always links `.build/debug` to its build directory, so a writer that
built the app had its #2968 export refused. Rejected: having the agent delete
build output before handoff, which leaves every toolchain's links blocking
and depends on agent behavior.

(Owner decision of 2026-11-18 in the #2382 exit run, applied as #3395;
[decision note](../../devlog/2026-11-18-1805-ignored-symlinks.md).)

## Revision 132 ("A Read-Only Live View of a Running Writer Comes Forward"):

1. **The operator may watch a running stage's writer, under five
   conditions** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Writer
   Outcome Authority). The view is read-only; the daemon pulls only the
   transcript, as untrusted bytes, and the writer gains no outbound channel
   or egress; its content is checked with
   a retained transcript's credential rules as the stream grows, before it
   leaves the daemon, and a match ends the view; it grants nothing, never
   affects the writer's stop, teardown, or outcome, and stores nothing it
   shows; and clients label it unverified agent output and render it
   inertly. It is the one exception to reading a writer's output only
   after the writer is gone. Reviewers and discussion replies are not
   covered.
2. **The evidence channel stays the only route that keeps a writer's
   transcript** (Sections
   [5.6](../plan.md#56-the-gauntlet-workspace-handoff-import-and-verification)
   and [12](../plan.md#12-exit-criteria-definitions)). The live view is neither
   gauntlet channel; content it shows without its scan, or anything it
   stores, counts as escaped output.
3. **The owner accepts the view's residual** (Section [14](../plan.md#14-risks)).
   Content the credential rules miss, such as an encoded or partial token,
   reaches the operator's clients while the writer runs, and content
   displayed before a later match can't be taken back, though that match
   withholds the whole retained transcript.
4. **Only the read-only view leaves Phase 3** (Sections
   [5.14](../plan.md#514-client-synchronization-and-conversations), Conversations and
   Discuss, and [11](../plan.md#11-roadmap-build-order-and-coordination)). Mid-turn
   steering, ACP interactive attachment, and live streaming of a discussion
   reply stay there.

Rejected: waiting for Phase 3's ACP attachment, which bundles the view with
steering; a writer-pushed stream, which gives the writer a new outbound
channel; and showing only the retained transcript after the run, which
leaves the operator an hour-long run with nothing to read.

Nothing in this revision is built yet: #1926 on tracker #3461 builds it and
chooses how the daemon pulls.

(Owner decision of 2026-11-19 on tracker #3461, from the owner's request in
#1926; [decision note](../../devlog/2026-11-19-1526-live-writer-view.md).)

## Revision 133 ("The Janitor Keeps an Expired Intent's Installation"):

1. **An expired intent no longer costs the operator its installation**
   (Section [10](../plan.md#10-operations-and-onboarding), GitHub App Agent Identity).
   The janitor keeps the one installation that matches the current epoch
   and revision's expired intent (owner, installation ID when known, and
   selected mode) until a replacement intent covers it or the operator
   removes it. It checks that match from the installation record alone,
   mints no token for it, gives it no coverage, and never reports it ready.
   On a trusted installation, the expired expansion's set is not drift, and
   coverage stays the trusted set.
2. **Expiry still grants nothing.** An expired intent authorizes no
   onboarding token and can't be promoted. A stale epoch, a superseded
   revision, another account, another installation on the expected account,
   identity drift, or a non-selected mode is removed as before.

Rejected: quarantine, which suspends and deletes the installation and bars
its ID from any later intent; a grant-read token for the kept installation,
which breaks the pre-token gate; and a second janitor journal or authority
document per exit root, which would let one janitor delete installations the
other trusts.

(Owner decision of 2026-11-19 in #3434, from #2382's exit run;
[decision note](../../devlog/2026-11-19-2313-expired-intent-keeps-installation.md).)

## Revision 134 ("Cordoned Runs Are the Default Writer Class"):

1. **A writer runs cordoned on the daemon's host by default** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Cordoned Runs). The implementer and the remediator run as ordinary processes
   under the owner's account, with no VM, held by fixed denials: no reading the
   owner's credentials or the login keychain or using them through a key agent,
   no reading or writing any instance's daemon state or the enrolled tokens,
   directly or through the container runtime, nothing started through launchd
   or Launch Services, no signal, attach, or daemon-socket connection outside
   the run, and no write to anything the daemon, import, clean verification, or
   publication trusts. The cordon denies only what it names. The harness's
   review of each action is a second check, not a boundary.
2. **The class is `cordoned_host_process`, with capabilities of its own**
   (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Operating Modes). `unattended` admits it on its own conformance. The runner
   minimum is per class: a cordoned run needs none of the ward's handoff or
   enforced-egress capabilities, and a warded run none of the cordon's. Its
   handoff exports only after the daemon shows that no process of the run is
   alive (Section
   [5.6](../plan.md#56-the-gauntlet-workspace-handoff-import-and-verification)).
   It runs on the daemon's host only, in every instance tier (Section
   [10](../plan.md#10-operations-and-onboarding)).
3. **Warded runs stay** for clean verification, which this revision leaves
   where it was; for the specifier, researcher, and reviewers; and for a
   writer run whose project or task the operator sets to warded, for
   material the owner doesn't trust or a grant of something sensitive beyond
   the project. The split is by what a run handles, never by
   whether the owner is present. A cordoned run reports its isolation class
   wherever a warded run does and is never recorded as warded.
4. **A cordoned writer holds its identity's token under
   `subscription_contained`** (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)). The
   token reaches the CLI alone, never argv, an environment, or a record, and no
   process the daemon starts carries a secret in its arguments or environment,
   so the class waits on #3550 for admission. The hold on
   `subscription_injected` stays; revision 95's wait for it no longer applies
   to a host-run writer.
5. **Its network comes in two steps** (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)):
   `host_open`, the host's network, until the network rule lands; then
   `host_web_read`, search and read anything, send nothing. Cordoned writer
   launches offer search and a daemon-run page fetch; #1659 stays open for a
   warded writer's launch and the review launches.
6. **A count bounds cordoned launches** (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency),
   Machine Capacity). They reserve no VM, so an operator-set cap per instance
   bounds them.
7. **Seeing its own work is standard:** renders, the built Mac app, and a web
   preview of a server the run starts. The Simulator is denied by default,
   because code in a device runs as the owner outside the cordon; running one
   is a per-run grant of its own kind, as full desktop control is, and either
   grant records the run as uncordoned.
8. **The owner accepts the residual** (Section [14](../plan.md#14-risks)),
   including what the spikes measured and no rule closes.

Rejected: hidden per-run accounts, which have no login session and so no
Simulator; a separate logged-in agents account, for its setup friction and a
manual login after each restart; one shared Linux VM, which serves Linux work
only; a guest Mac for all agents, a fixed block of memory; a deny-by-default
box, where agents hit walls and the owner maintains exceptions; proxy
credential substitution, the reason revision 103 holds
`subscription_injected`; and two accounts per run to keep the token from
tools.

Nothing in this revision is built yet: tracker #3462 builds it.

(Owner decisions of 2026-11-19 and 2026-11-20 in #3464, from the #3463 and
#3526 spikes; [decision note](../../devlog/2026-11-20-2237-cordoned-runs.md).)

## Revision 135 ("A Cordoned Candidate Is Verified Cordoned"):

1. **A cordoned candidate's macOS-host checks run cordoned** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Verification). They run on the daemon's host as the daemon's own account,
   under a verifier rule file, in every instance tier, and the verdict is
   recorded as cordoned. The job holds no credential and runs no agent, and
   it captures in-process renders only, never a Simulator, a window, or the
   screen. The recipe's Linux commands stay in the ward.
2. **The candidate's writers pick the class** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Verification). A candidate is verified cordoned only when Freeside runs
   wrote every change in it and each ran cordoned, in every verification of
   it. A warded candidate, one a warded or uncordoned run helped write, and a
   head with any change no Freeside run wrote keep the slot executor, which stays for them. A cordoned job whose
   class has no current proof is refused, never moved; the operator may send
   a project's or a task's cordoned candidates to the slot executor by an
   explicit setting, and the verdict is then the slot executor's.
3. **The class is `cordoned_host_verification`, with four capabilities of its
   own** (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes)):
   read denial, confinement, host protection, and a proven job end.
   `unattended` admits it on its own conformance, on the daemon's host only,
   and not before #3550 keeps secrets out of every process the daemon starts.
   It proves no teardown by uid, no packet filter, and no login session of
   its own.
4. **The writer cordon widens to keep writers out of a job** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Runs): no read or write of a job's own directories, no write to the cordoned
   verifier's own toolchain and caches or to the preferences a job reads, and
   no bind of a job's ports. The owner's temporary directory and Clang module
   cache stay shared. `supports_cordoned_daemon_protection` proves it,
   without a new name.
5. **A count bounds cordoned verification jobs** (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Machine
   Capacity): an operator-set cap per instance, separate from the cordoned
   writers' cap, with a visible hold over it.
6. **The owner accepts the residual for cordoned candidates** (Section
   [14](../plan.md#14-risks)): the shared temporary directory and Clang module cache,
   readable environments, the pasteboard and possibly the screen, helpers
   launchd starts, teardown by sandbox membership, and one network layer.

Rejected: keeping all verification on the slot executor, the cordoned-verifier
spike's recommendation, because it runs two jobs at once and needs hidden
accounts, a root helper, and a reinstall to change either, while a cordoned
candidate has already run as the owner and the daemon and App key already
rest on the cordon; a macOS VM per job on the reference host (#3136), not yet
measured and held to two guests per host by the kernel quota, which the owner
revisits with the slot executor; and verification on the Mac mini, which the
owner decided is not its first job.

Nothing in this revision is built yet: tracker #3462 builds it.

(Owner decisions of 2026-11-20 on #3464, from the #3526 spike; #3548;
[decision note](../../devlog/2026-11-21-0854-cordoned-verification.md).)

## Revision 136 ("React to a Published Pull Request's Required Check"):

1. **Freeside reads the required check while the ready card is open**
   (Section [7](../plan.md#7-review-policy)): every check the target branch requires,
   from the GitHub Actions jobs on the head it handed off, shown on the card
   as pending, passed, or failed. The card is shown with the check's state,
   not held until it settles. This replaces the named gap of "Freeside neither
   requires nor verifies them" for that interval; the gap stays for later
   tips and after the card closes.
2. **A failed job that never got a runner is rerun,** at most twice per head,
   on a token narrowed to rerunning. The App gains `actions: write`, which the
   owner accepts on GitHub; until then nothing reruns.
3. **A job that failed at a step starts a check-failure cycle** on the head
   Freeside published, run as a hand-back cycle is, under its own authority:
   it never adopts a head someone else pushed.

Rejected: holding the ready card until the check settles, because the card is
what the reconciler observes a published pull request through; a project
setting that names the check, because the base branch already says which
checks it requires; reusing the hand-back authority, because that authority
adopts a head Freeside did not push; and rerunning without a new permission,
which GitHub doesn't allow.

(Owner decisions of 2026-11-24 on #3598, from #2382's routing rerun;
[decision note](../../devlog/2026-11-24-2350-required-check-reaction.md).)

## Revision 137 ("Cordoned Runs on Several Hosts"):

1. **Cordoned runs execute on any eligible host, as its run account** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned Runs
   and Execution Hosts). One daemon, on the daemon's host, starts them. The
   run account is the owner's there and the standard account `agent` on an
   extra host. Cordoned is the first runner class and the ward the second.
   Writing, remediation, and their checks go first to the host that holds
   the task's worktree, then to the least loaded; specification, research,
   review, import, publication, and every warded launch stay on the daemon's
   host.
2. **An extra host holds no stored credential** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Execution
   Hosts). The token travels with each launch to the run's supervisor on an
   inherited pipe, never through a login shell. A host is trusted with each
   run's token while it runs, the task's inputs, and its report of a run's
   end and a verdict; the owner's unconfined sessions on the run account are
   inside its trust, and no cordoned run is, though code a run plants for
   those sessions runs with their reach. Nothing on the run account can
   replace the program that starts runs. The operator names each host once;
   the daemon authenticates a host before each launch; a host runs the
   daemon's build, replacing revision 116's protocol-version rule. Revision
   94's runner, pairing, and token volumes leave the plan body, and warded
   launches stay on the daemon's host until a later revision. No execution
   host runs a self-hosted Actions runner.
3. **A cordoned candidate gets a self-check on a host** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Verification). After import, on a fresh checkout of the imported commit,
   under the writer's cordon with no credential and no agent. It proves the
   recipe passed there for that commit, not a clean room; CI and the owner's
   review are the independent check, and a project with no CI says so on its
   pull request. Revision 135's class and its walls go. A failed required
   command still blocks publication.
4. **The Simulator and desktop control are standing project settings**
   (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Cordoned Runs), honored only on a host whose run account isn't the daemon
   owner's and recorded as uncordoned. Desktop control covers capture and
   input, needs the console approvals, runs only while the run account holds
   the console, one run at a time per host, and, until a host proves that
   runs without it can't capture or type (#3602), an approved host runs only
   projects with it. A Simulator run exports only after its devices are shut
   down and deleted. Revision 134's per-run grants go.
5. **Hosts are fleet-managed and show trouble as states** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Execution
   Hosts). Freeside asks for no step per run and none of its own per host; the
   console steps macOS requires are fleet setup. No desktop session, no
   reach, a failed proof, or another build makes a host ineligible with one
   `advisory` item that clears itself (Section [4](../plan.md#4-the-attention-model));
   a lost host stays the owner's call.
6. **One count per host and instance, with a default, and a pressure hold**
   (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency),
   Machine Capacity), covering writers and checks; the limits are five.
7. **The open network stays on every host** (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)); #3476 and
   #3477 are held until extra hosts run.
8. **A project may onboard with no project image** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Golden Agent
   and Project Images): its recipe is bound by its own digest, it runs
   cordoned only, and every candidate of it gets the self-check.
9. **Each project's files pick tool versions** through native managers, on
   a fixed `PATH` list the same on every host; mise waits on #3599 and #3601.
   What Freeside itself runs on a host comes from paths no run can write.
10. **The operator can steer a running writer** (Section
    [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Writer
    Outcome Authority), on a tracker started by fiat; ACP interactive
    attachment stays in Phase 3.
11. **The owner accepts the residuals** (Section [14](../plan.md#14-risks)): a run
    reads what the account holds beyond the fixed denials and the
    environments of the account's processes, and writes shared caches and
    startup files that run later outside the cordon; a Simulator or desktop
    run reaches everything `agent` can, and a desktop run can type into any
    app in the session; a run's browser has its own sandbox off; two
    Simulator services outlive a Simulator run; the owner's unconfined
    sessions, and code a run plants for them, reach the program that starts
    runs; and a host supplies the self-check verdict.

Rejected: the plan's dial-out runner with pairing, more than a cordoned run
needs and a host credential the owner's sessions could read; a command over
SSH per launch, which passes the token through a login shell a run can
rewrite; per-run grants for the Simulator and the desktop, recurring owner
work; a broker for Simulator operations; a per-run Simulator device set as
isolation, which nothing makes a run use; verification in the writer's
worktree first, which needs new binding logic; ending a run lost
automatically when its host is unreachable, which a network fault would turn
into duplicate writers; killing a run under memory pressure; and capability
labels and tool probes per host, since the fleet keeps hosts uniform.

Nothing in this revision is built yet: tracker #3462 builds it, and the first
cordoned run on an extra host waits on #3602; #3600 and #3603 have added the
denials of the owner's files the spike found readable.

(Owner decisions of 2026-11-24 on #3597, with that issue's recommended
answers to its open decisions, measured by the #3596 spike
([report](../spikes/cordoned-shared-host.md));
[decision note](../../devlog/2026-11-25-0151-cordoned-runs-on-hosts.md).)

## Revision 138 ("Trusted Warm Build Caches"):

1. **A ward room may start from a trusted build cache** (Section
   [6](../plan.md#6-verification), Trusted Build Caches). The daemon builds a Go build
   and lint cache only from a commit on the default branch, in a clean ward
   room that starts cold, by the approved recipe. The cache is content-addressed and bound to
   the toolchain and project image digests. A room receives it read-only and
   copies it into its own writable cache, and nothing a writer, candidate, or
   verifier writes reaches a stored cache. It covers verification,
   handoff-check, and warded writer rooms; the cordoned self-check and the
   slot executor keep their caches.
2. **A seeded room is still a clean room, and an unusable cache decides no
   verdict** (Section [6](../plan.md#6-verification), Trusted Build Caches). A seeded
   run executes every test it selects; no test result is reused. A cache
   that is missing, mismatched, or refused means a cold run, never a failed,
   skipped, or passed check.
3. **The proof names the cache as evidence of what ran** (Section
   [6](../plan.md#6-verification), The Verification State Algebra): its digest, or that
   the run was cold, the way it names the base. It is not a match key, so a
   later cache build leaves a proof valid.
4. **The cache is control-plane state, not continuity** (Section
   [5.8](../plan.md#58-control-plane-trust)). No invocation writes it, so the rule
   against carrying state from one invocation to another still holds.
5. **The owner accepts the residual** (Section [14](../plan.md#14-risks)): building
   the cache runs merged code, and a seeded run trusts Go's cache keys.

Rejected: one cache that every room shares and writes, as the cordoned
self-check's host caches are, and writing a candidate's cache back, since
either lets a candidate plant output a later run trusts; reusing test
results, since a cached pass is not a run; making the cache digest a match
key, since a seeded and a cold run prove the same thing and a key would void
same-head verification reuse (#3445) each time a new cache is built; and
building the cache by compiling and linting alone, so no repository code runs
while it is written, which the approved-recipe rule replaces.

Nothing in this revision is built yet: #3414 builds it for verification
rooms, then a later unit for warded writer rooms, on tracker #3418.

(Owner's throughput assessment of 2026-11-18 and the rules set in #3409;
[decision note](../../devlog/2026-11-28-0909-trusted-build-caches.md).)

## Revision 139 ("Delegated `prod` Lifecycle"):

1. **The owner may delegate `prod`'s lifecycle commands to a proof session
   for one run** (Section [10](../plan.md#10-operations-and-onboarding),
   Environments). The owner grants it in their own words in that run's
   session; nothing else grants it, and it ends when the run's close-out is
   recorded or the session ends.
2. **The delegation covers a closed list** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments): the `prod`
   installer from a default-branch build, the installed app's `daemon
   start|stop|status`, killing the `prod` daemon for launchd to restart,
   `freesided execution pause`, `resume`, and `status`, a backup of
   `prod`'s database, and a restart of the Apple `container` service. The
   onboarding approval, merging real-work pull requests, exit dispositions,
   and everything the list doesn't name stay the owner's.
3. **A delegated session backs up first and hands back** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments). It backs up
   `prod`'s database before its first command that changes `prod`, keeps
   the backup, and at close-out resumes a `prod` it paused and leaves the
   daemon running.
4. **The owner's harness enforces it, not the daemon** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments). The repository
   stores no grant, and nothing in the daemon checks one.
5. **Revision 125's operator-only pause changes** (Sections
   [5.2](../plan.md#52-the-daemon-and-its-supervisor) and
   [10](../plan.md#10-operations-and-onboarding), Environments): in a delegated run the
   session runs `execution pause` and `execution resume`.

Rejected: an agent-owned production host, since a second agent-controlled
App on a repository whose `main` needs no approving review could merge; a
scoped client credential, since a daemon credential can't authorize launchd
or operating-system actions; and keeping every `prod` command with the
owner, which costs the owner's time while `prod` runs no real work to
protect.

Revisit once Stage 1 of tracker #3201 lands and `prod` carries real work.

(Owner decision of 2026-11-28 on #3754;
[decision note](../../devlog/2026-11-28-1030-delegate-prod-lifecycle.md).)

## Revision 140 ("Stage 1's Live Run Shows the Outcome"):

1. **Live runs show Stage 1's outcome**
   (Section [11](../plan.md#11-roadmap-build-order-and-coordination), One Daemon for
   Every Project, in Three Stages): a real Freeside issue reaching a ready
   pull request on the installed daemon, the run recovered after `kill -9`
   and, on that recovered install, a card approved from the phone with no
   new pairing; and a deputy run completing after `execution pause` and
   `prod` executing again after `execution resume`. "Live runs" lets the
   deputy evidence come from a later exit run; the phone approval stays
   with the recovered install.
2. **Automated tests show that neither process opens the App authority
   beside the other** (same section), which a live run can show only as an
   absence.
3. **The memory waits stay with a live run until automated tests show
   both as the daemon composes them** (same section): image upkeep's and a
   scheduled proof pass's, on a full budget. The live form needs a writer, a
   push, and a scheduled pass to meet on a full budget, which the 2026-11-26
   attempt never reached.

Rejected: keeping every clause in the live run, since that attempt spent
the owner's hour and reached none of #3208's six steps; and moving the
crash or phone clauses to tests, since they are the tracker's stated
outcome and the phone must keep the pairing it had before the crash.

#3785 adds the tests for both waits where the daemon composes them, and #3797
those for a push reaching upkeep; until both merge, #3208 keeps its memory
step.

(Proposed in #3755; the owner accepts it by merging its pull request;
[decision note](../../devlog/2026-11-28-1153-proof-step-classification.md).)

## Revision 141 ("Tag and Hold for Simulator Devices"):

1. **A Simulator run's host deletes the devices the run marked and holds for
   the rest** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Runs and The First Ward Gate). Each run gets a prefix for its devices'
   names. At its end the host deletes each device that carries it and wasn't
   there before the run, and the export waits, with no timeout, while any
   other device that wasn't running at the start is running. This narrows
   revision 134's "the devices the run created", which macOS gives no
   reliable way to tell.
2. **The owner accepts two limits** (Sections
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes) and
   [14](../plan.md#14-risks)): a stopped device without the prefix stays, with whatever
   the run put in it, so a run can stop one before it ends and avoid the
   hold; and a device already running when the run started isn't covered.
3. **One Simulator run per host at a time** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Runs), held runs included. The plan left this to the unit that builds
   the device shutdown, if it couldn't tell one run's devices from another's.

Rejected: deleting every device that appears during a run, since the owner's
sessions share the run account and make devices too; one run at a time as
the whole answer, since it separates runs from each other but not from those
sessions; and a new or reused host condition for a busy host, since
`cordoned_count_full` already means busy and `no_simulator` means the host
can't run the Simulator at all.

(Owner decision of 2026-11-28 on #3630;
[decision note](../../devlog/2026-11-28-1445-simulator-tag-and-hold.md).)

## Revision 142 ("Landing Queue"):

1. **Landing owner-approved PRs is a deferred capability** (Section [5.19](../plan.md#519-deferred-subsystems-provisional-contracts),
   [Landing Queue](../plan.md#landing-queue-withdrawn)), placed in Phase 2 (Section [11](../plan.md#11-roadmap-build-order-and-coordination)).
   A new component is the sole lander for a repository. It lands one PR at a
   time in approval order, holds a PR behind its recorded prerequisites, and
   cleans up after each merge. An approval binds to the exact head and the
   current work-unit binding. It carries to the queue's own clean rebase of
   that head and to no other push, and the required checks on the rebased head
   replace re-verification and re-review.
2. **A human decision on each PR stays the checkpoint** (Section [2](../plan.md#2-goals-and-non-goals), Non-Goal
   1). Today that decision is the merge. For a head the owner approved, the
   merge step may be delegated to the queue once a phase builds it. Whether
   any class of change earns automatic merge stays open.
3. **The queue hands back and reworks nothing** (Sections [5.19](../plan.md#519-deferred-subsystems-provisional-contracts) and [7](../plan.md#7-review-policy)).
   Section [7](../plan.md#7-review-policy)'s hand-back cycle does the rework. Its named gap after the ready
   card closes now links the contract and stays a gap.
4. **A target-branch advance alone still starts nothing** (Sections [5.16](../plan.md#516-the-durable-scheduler) and
   [7](../plan.md#7-review-policy)). Landing is neither a schedule kind nor a scan. The queue reads a PR
   against the tip only when it selects that PR.

Rejected: a periodic landing sweep, since reconciliation can already observe
approvals; a scan initiator in `propose` mode, since it would ask the owner to
approve what they already approved; the label alone, since it can't bind a
head; a reconciler hook, since it can't order PRs or hold a lock; the queue
reworking PRs, since the hand-back cycle already does; and the queue editing
tracker issues, since they are this repository's convention and the recompute
replaces the edit.

(Owner decisions of 2026-10-20, 2026-11-11, and 2026-11-28 on #2079;
[decision note](../../devlog/2026-11-28-2155-landing-queue.md).)

## Revision 143 ("Paired Clients Learn Configured Projects Without a Seed Task"):

1. **A paired client learns configured projects before any task exists**
   (Section [5.11](../plan.md#511-github-integration-reconciliation-plus-intake)):
   a paired client learns the projects the client-task policy file configures,
   even when a project has no tasks yet, so a project's first task can come
   from the client composer rather than `freesided submit` on the host.
2. **Only client-submission projects are offered, additively** (same section):
   the offered set is the projects the client-task policy file configures
   rather than every onboarded project, and the contract extension stays
   additive so newer clients keep syncing with older daemons.

Rejected: listing every onboarded project, which would offer projects client
submission refuses; bumping the sync revision on every daemon restart, which
would force a full resync on unrelated restarts; and carrying only a digest on
the heartbeat, which adds a second representation for a small list already in
memory.

(Proposed in #1332; the owner accepts it by merging its pull request;
[decision note](../../devlog/2026-11-28-2050-bootstrap-project-list.md).)

## Revision 144 ("The New Build's Proof Reads an Old Build's Run"):

1. **A started cordoned run's end is read on its host's current proof**
   (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Execution Hosts): once such a run has started, the passed proof of the
   configuration its host runs now authorizes reading its end. Its admitted
   configuration still authorizes its launch, and nothing else does.

Rejected: leaving the launcher's hash out of the configuration digest,
superseding a started run's admission, ending the run lost without asking its
host, and dropping the configuration check with no check before a relaunch.

(Proposed in #3855; the owner accepts it by merging its pull request;
[decision note](../../devlog/2026-11-29-1719-collect-after-build-replaced.md).)

## Revision 145 ("An Approved Host Runs Cordoned Work on Its Own Proof"):

1. **The desktop fallback lifts per host** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Runs): a current cordoned pass, made under the approvals the host holds
   now, opens an approved host to cordoned writers and checks again. Without
   one, the host runs only projects with the desktop setting, in every
   operating mode. A host whose launching program is inside an app bundle, is
   started from a terminal, or holds only one approval can't have that pass.
   A Simulator-only run stays refused on an approved host.
2. **The daemon's host keeps its rule** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Host states):
   it runs no cordoned work while the program that starts runs there holds
   either approval, and no proof lifts that.
3. **The owner accepts two risks** (Section [14](../plan.md#14-risks)): code a cordoned
   run leaves on an approved host for a later desktop-control run to execute
   with the approvals, accepted on 2026-11-30; and an approval given to a
   program a cordoned run can start, which would reach it, inferred and not
   measured, accepted with this revision while #3912 is open, and after it
   for what #3912 doesn't cover.

Rejected: keeping cordoned work refused on every approved host, for either
risk; lifting the fallback on every host from one host's measurement; and
claiming that a pass shows a run can't capture or type by any route, since it
doesn't try System Events.

(Proposed in #3911; the owner accepts it by merging its pull request;
[decision note](../../devlog/2026-11-30-2230-desktop-fallback-per-host.md).)

## Revision 146 ("Antigravity Runs on a Sign-In Its CLI Holds"):

1. **Antigravity's CLI is a third harness, on the owner's personal plan
   sign-in** (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Antigravity:
   A Sign-In the CLI Holds; Section
   [5.3](../plan.md#53-execution-stagedriver-and-reviewsource)): the reviewer and the
   shadow reviewer over headless `-p` now (the reviewer phase), on the
   conditions #3939's spike note sets, and a writer over ACP (the writer
   phase) planned for Phase 2 (Section
   [11](../plan.md#11-roadmap-build-order-and-coordination)), starting after the reviewer
   phase's exit proof and the owner's go. A launch that ends in a structured answer
   uses `-p`; an open-ended writer run uses ACP.
2. **The daemon never reads, refreshes, copies, stages, or substitutes an
   Antigravity credential.** The unmodified, pinned CLI signs in and renews,
   on a Freeside-owned home that every run mounts read-only and only a
   sign-in mounts writable, alone, kept apart from every run by the
   identity's lease. The daemon-authored volume, the account binding read
   from the credential, the manifest digest and expiry, admission's store
   clauses in steps 3 to 5, the account probe's account facts, and the
   integrity probe each give way to a stated replacement (Sections
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency),
   [5.8](../plan.md#58-control-plane-trust), and
   [10](../plan.md#10-operations-and-onboarding)).
3. **One Google account per deployment,** with no pool, rotation, or routing
   across Antigravity accounts (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency),
   Multi-Subscription per Provider).
4. **A reviewed repository's Antigravity configuration never runs or governs
   its review:** the launch removes the CLI's configuration files from the
   reviewed tree, and git history keeps them (Sections
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency),
   [5.8](../plan.md#58-control-plane-trust), and
   [12](../plan.md#12-exit-criteria-definitions)).
5. **No run spends purchased credits, telemetry stays off on the account,
   and a private repository's content reaches Antigravity only for a project
   whose owner chose that** (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)).
6. **One standing approval per enrollment** names each kind of call the
   daemon makes without a person: in the reviewer phase, a review, a model list, a usage
   reading, and a proof launch. Every real sign-in waits for the owner.
7. **Google models only; judgment calls, specification runs, the
   researcher, and review steering stay off Antigravity; and it runs only in
   a ward on the daemon's host** (Sections
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency) and
   [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry)).
8. **Provider-side web search and subagents are accepted for an Antigravity
   review** (owner, 2026-12-02), which settles #1659 for it, and **a review
   with no structured answer is a failed review** (Section
   [7](../plan.md#7-review-policy)).
9. **Proposed, for the owner to accept or drop in review: a usage
   ceiling** that marks an Antigravity window exhausted at 10% remaining
   (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)).
10. **Section [14](../plan.md#14-risks) carries the terms risk,** with the terms read
    on 2026-12-02 and their silence on unattended use, **and the CLI-held
    sign-in's residuals,** including what the spike left unproved.

Rejected: a daemon-held token with daemon refresh, as Codex has (the terms
forbid using the credential outside the official runtime); substituting the
token at the proxy (the same ban, and the ban on modifying or bypassing the
runtime); a Gemini API key (a different route under different terms, not the
plan sign-in); several accounts (the owner's reading of the ban on pooling
entitlements); a fourth credential mode (the mode says who holds the token,
which is still the CLI); and a revision written and held before the spike.

(Owner decisions of 2026-12-01 and 2026-12-02, recorded in #3938, on #3939's
[spike note](../../devlog/2026-12-02-1100-antigravity-spike.md); the owner
accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-02-1149-antigravity-third-harness.md).)

## Revision 147 ("A Delegated Proof Session Sets Up, Submits, and Watches Its Run"):

1. **The one-run delegation also covers the `prod` commands that set up,
   submit, and watch a proof run** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments). Against `prod`'s
   database: `freesided settings set` and `settings set -clear` for the
   sections the proof's contract names, `execution-host-count set` and
   `clear`, `set-pool-limit`, `submit` of a new task for the issues the
   owner or the proof's contract names, and the read-only `settings
   show`, `inspect`, `auth list`, and `execution-host list`. The grant stays
   one run long, in the owner's own words in that run's session, enforced
   by the owner's harness permission rules, and closed. It replaces
   Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)'s
   rule that the operator records each pool's limits.
2. **The session restores what it changed** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments). Before its first
   change to a settings section, a host's count, or a pool's limits, it
   records the current value; at close-out it restores each one unless the
   proof's contract says to keep the new value, and reports any value it
   couldn't restore.
3. **The owner keeps the rest** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments): `kill -9`,
   `freesided onboard` and its approval, including a `settings set` of a
   project's approved recipe or recipe binding, every `auth` command but
   `auth list`, `renew-codex`, `rig recover`, `execution-host add`,
   `remove`, and `public-key`, `settings import`, `submit` with
   `-replace`, `-retry-submission-id`, `-task-line`, or `-attach`,
   `launchctl`, edits under `prod`'s state root, the `dev` tier, physical
   devices, merging real-work pull requests, exit dispositions, the
   go-ahead to change `prod` or to submit, and the choice of which issues
   to submit.

Rejected: the owner pasting the commands at set points during the run,
which keeps the owner at the keyboard for steps that need no judgment;
and covering the other `execution-host` verbs, since `add` and `remove` add or
drop a host the daemon trusts, and `public-key` prints the daemon's own
key, writing one under its state directory when none exists, which a
run's setup doesn't need.

(Owner decision of 2026-12-04, in the `Plan #3475` session, on the owner's
2026-12-03 answers in
[`devlog/2026-12-03-1119-proof-substitution-answers.md`](../../devlog/2026-12-03-1119-proof-substitution-answers.md);
#4040; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-04-0957-delegate-prod-run-setup.md).)

## Revision 148 ("A Person Adopts a Swift Manifest Change on a Card"):

1. **Image upkeep answers a Swift manifest change with an adoption card**
   (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Project-image upkeep). The card is bound to its refusal record, the
   package directory, and the SHA-256 digests of the tip's `Package.swift`
   and `Package.resolved`. Approving it records that pair for the
   repository, and upkeep rebuilds at any tip whose manifests equal an
   adopted pair. An unsupported Swift input or an unreadable manifest
   still raises neither a card nor a task, and a publication rebuild
   never reads an adopted pair.
2. **The image-policy adoption card may carry Swift manifest digests**
   (Section [5.8](../plan.md#58-control-plane-trust)), beside the recipe digest and
   registry hosts, and only for a Swift-manifest-class refusal.

Rejected: narrowing the gate so a `Package.swift` change that leaves the
dependencies alone rebuilds without a person, since `Package.swift` is
Swift code whose dependencies can't be read without running it, and the
image bakes platform-conditional packages `Package.resolved` doesn't pin;
and re-onboarding the project for each change, which revision 98 rules out
as the normal loop.

(Planned in #4316; the owner accepts the revision by merging its pull
request;
[decision note](../../devlog/2026-12-07-0956-swift-manifest-adoption.md).)

## Revision 149 ("Automated Tests Show Part of Stage 2's Exit"):

1. **A live run still shows Stage 2's outcome** (Section
   [11](../plan.md#11-roadmap-build-order-and-coordination), One Daemon for Every
   Project, in Three Stages): tasks from two projects on different images
   in flight at once in one daemon, with the only waits observed the five
   resource limits, a project's own state, and bounds kept on purpose. A
   test shows one named wait at a time, never that nothing else made a
   task wait.
2. **Overlapping verifications and per-project readiness stay with a live
   run until automated tests show them** (same section). #3871 makes two
   projects' verifications overlap on one daemon, and #3878 breaks one
   project's readiness in the set the daemon composes for two served
   projects and shows the gates where work starts hold only that project.
3. **Automated tests show that one project's stalled calls hold up no
   other** (same section). #3873 holds one project at its push and at the
   publisher's first GitHub call after it, and #3872 at its provider calls
   and at all its calls together; in each, the other project still reaches
   its pull request. These clauses have no live form, since nothing stalls one
   project's calls on a running daemon.
4. **Stage 2 counts five resource limits** (same section), the five
   Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)
   lists, with the cordoned count on each host as the fifth. The plan's
   text already said five; the owner settled on 2026-12-09 that Stage 2's
   proof counts five too.

Rejected: building a runtime stall of one project's calls (#3875, closed
as not planned) to keep the stalled-call clauses in the live run, since it
means new code in the token-bearing GitHub, git, and research transports,
and egress control over writers that call the provider from inside their
ward or cordon, all to stage one proof.

(Planned in #3874; the owner accepts the revision by merging its pull
request;
[decision note](../../devlog/2026-12-09-0921-stage-2-exit-tests.md).)

## Revision 150 ("Cordon Every Agent Role Under Two Execution Modes"):

1. **Two execution modes replace the role split, with cordoned mode as the
   default** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Runs, Operating Modes, and Execution Hosts; Sections
   [1](../plan.md#1-what-freeside-is), [2](../plan.md#2-goals-and-non-goals),
   [5.1](../plan.md#51-overview), [5.3](../plan.md#53-execution-stagedriver-and-reviewsource),
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency),
   [10](../plan.md#10-operations-and-onboarding),
   [11](../plan.md#11-roadmap-build-order-and-coordination), and
   [15](../plan.md#15-naming-and-references)). A project runs in cordoned mode (the
   default) or ward mode, with no mixing; the existing per-task setting can
   still put one task in ward mode, only in a project with a project image. In
   cordoned mode, every role (specifier, researcher, implementer, remediator,
   reviewer, and shadow reviewer) runs under the cordon, and every recipe
   command runs as a cordoned check on a host unless the operator's explicit
   setting sends a task's macOS-host commands to the slot executor. In ward
   mode, every role runs in a ward and candidates are verified in a clean
   room. A project moves to cordoned mode only once every cordoned launch its
   roles and recipe need has passed conformance; until then it keeps running
   as it does today, the one exception to no mixing, and how an existing
   project moves (Freeside's own and its `history` commands included) stays
   with #4003 and the units this revision calls for. A task's mode can only
   tighten once the task is admitted: a move to ward mode applies from its
   next admission, and a move to cordoned mode only to tasks not yet
   admitted, so a candidate a warded run helped write is always verified in
   ward mode. Execution mode is separate
   from operating mode (`attended_dev` or `unattended`). The newly cordoned
   roles stay on the daemon's host in this revision, with fleet placement of
   every role as later work. The Simulator and desktop-control settings stay
   limited to writers and checks only.
2. **Cordoned mode starts no ward** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Verification and macOS Execution; Sections
   [5.5](../plan.md#55-the-ci-trust-boundary),
   [5.6](../plan.md#56-the-gauntlet-workspace-handoff-import-and-verification),
   [5.15](../plan.md#515-evidence-and-images), [6](../plan.md#6-verification), and
   [7](../plan.md#7-review-policy)). Every candidate in cordoned mode gets cordoned
   checks for every recipe command (including commands naming the project
   image's room and adopted hand-back heads, unless the operator's explicit
   setting sends a task's macOS-host commands to the slot executor), so the
   repository's CI and the owner's review are the independent check for every
   candidate in cordoned mode. `history` recipe commands keep today's rule on
   the cordoned-check path (refused) until #4003 decides Freeside's own switch
   and `history` commands. Image and build-cache upkeep, which keep a project
   image ready for ward mode, are unchanged. The operator's explicit
   slot-executor setting stays available for tasks in projects with a project
   image.
3. **Adapter conformance gates every cordoned role and harness** (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Admission and
   Antigravity; Section [7](../plan.md#7-review-policy)). A harness runs a role cordoned
   only on a passing conformance record covering that cordoned launch,
   including the review floor for a cordoned reviewer (fresh context, a
   checkout it can't write, and no read of its task's writer worktree or any
   writer run's saved session, a requirement not built yet that both the
   host's proof and the adapter build's conformance record must show). A
   cordoned-mode project whose selected reviewer lacks that record has review
   refused under a visible hold and never moved to a ward. A shadow reviewer
   whose harness has no such record is refused under its own visible hold and
   never holds the routed review. Until a cordoned Codex review launch passes
   conformance, a cordoned-mode project needs a Claude reviewer; Antigravity
   serves ward mode only until a cordoned launch passes.
4. **Newly cordoned roles take `host_open` without waiting for #3477, and
   cordoned reviewers accept the shared-host residual** (Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Machine
   Capacity and Research for the Specifier; Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Runs; Section [7](../plan.md#7-review-policy); Section [14](../plan.md#14-risks)). Cordoned
   specifier, researcher, and reviewer launches run under `host_open` while
   keeping their existing launch shapes (no web tool on the specifier; search
   as the researcher's only tool on questions alone; both reviewers keep their
   review tools unchanged), count against their host's cordoned count, and
   hold a usage-pool slot until no process of the run is alive. A cordoned
   reviewer shares the daemon's host with writers, as the owner accepted for
   cordoned checks (revision 137).

Rejected: keeping the writer-only role split recorded on 2026-11-19 (which the
owner corrected as misstating the decision, "The goal was to have EVERYTHING
on cordon", and which left #3475 paying ward handoff retries and up to 14.8 GB
of ward VM memory during verification and review); keeping project-image
verification commands in a ward in cordoned mode; reading a task's mode at
each admission (which would let a cleared ward setting move untrusted code to
host checks); silently moving a cordoned-mode review to a ward when a harness
lacks a cordoned review record; blocking cordoning the specifier and
researcher on #3477; and requiring fleet placement of every role in this
revision.

(Owner decisions of 2026-12-09, correcting the 2026-11-19 record on #3464;
planned in #4380; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-09-0934-cordon-every-role.md).)

## Revision 151 ("A YAML Comment Change Isn't Drift"):

1. **The workflow audit ignores YAML comments** (Section
   [5.5](../plan.md#55-the-ci-trust-boundary)). It records each workflow and local
   action YAML file with its YAML comments removed, only when its parser
   confirms the removal changes nothing else, so a merged change to
   comments alone needs no profile review. Any other byte change still
   drifts, including a `#` line inside a script or a quoted string. The
   audit's derived facts and the `issue_comment` and `issues` workflow
   digests still read every byte.

Rejected: comparing parsed documents, which would trust that our parser
agrees with GitHub's on everything rather than only on what a comment is;
and keeping profiles approved before this revision valid, which would need
a second digest and would leave them comment-sensitive until re-approved.
Each onboarded repository drifts once after the upgrade, and the owner
re-onboards it once.

(Planned in #4369; the owner accepts the revision by merging its pull
request;
[decision note](../../devlog/2026-12-09-1600-yaml-comments-not-drift.md).)

## Revision 152 ("The Operator May Watch a Running Reviewer"):

1. **A running reviewer joins the live view, under the writer's five
   conditions** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Writer
   Outcome Authority). "Reviewer" covers the routed reviewer and the shadow
   reviewer. The view stays read-only, daemon-pulled, scanned before
   display with the same credential rules, granting nothing, and labeled
   unverified and inert. For a reviewer it is never a finding, a verdict,
   evidence, or an outcome signal, it stores nothing it shows, and a pull
   never delays or changes the reviewer's result, stop, or teardown.
   Steering stays a writer's: nothing sends input to a running reviewer.
2. **The read, not where the output sits, makes it safe beside a review
   credential** (Sections
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency) and
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes)). The
   daemon runs its own fixed read of the reviewer's output, at the place
   it already reads that output once the reviewer ends. The read runs
   nothing the reviewer can change, takes only a regular file, follows no
   link, and never reads the credential or the reviewer's home, so
   Antigravity's invariant holds.
3. **The owner accepts the reviewer residual** (Section [14](../plan.md#14-risks)).
   Content the credential rules miss reaches the operator's clients while
   the reviewer runs, including the review credential its run holds, an
   Antigravity sign-in among them, and a credential whose shape no rule
   names, such as a Codex sign-in today, passes the scan even in plain
   form. For a shadow reviewer, and for a routed one whose output isn't
   kept, such as one stopped or lost mid-run, no client would otherwise
   see that raw output. A routed reviewer's kept output is already shown
   after the run without a credential scan (#4412), and a match in the
   view doesn't withhold it.
4. **Discussion replies and every other judgment call stay unread while
   they run** (Sections
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes) and
   [5.14](../plan.md#514-client-synchronization-and-conversations)).

Rejected: reviewers staying unread while they run, which leaves the
operator a long review with nothing to read; and a separate, weaker set
of conditions for reviewers, since a reviewer's run holds a credential as
a writer's does and its output is no less agent-controlled.

Nothing in this revision is built yet: #4398 builds the reviewer's view.

(Owner decision of 2026-12-08 that having no live view outside
implementation is a problem; planned in #4411; the owner accepts the
revision by merging its pull request;
[decision note](../../devlog/2026-12-09-1302-reviewer-live-view.md).)

## Revision 153 ("Freeside Builds No Lander"):

1. **The landing queue is withdrawn** (Section [5.19](../plan.md#519-deferred-subsystems-provisional-contracts), Landing Queue).
   Freeside builds no lander. Merging stays on GitHub, outside Freeside,
   by whatever process the project runs, such as this repository's
   `land-approved-prs` skill. Goal 7 is unchanged. Freeside publishes
   ready PRs and reworks the PRs handed back to it (Section [7](../plan.md#7-review-policy)).
2. **A lander is a repository role, and Freeside acts for one operator**
   (Sections [1](../plan.md#1-what-freeside-is) and [5.19](../plan.md#519-deferred-subsystems-provisional-contracts)). A lander inside the daemon would either run
   beside another lander, with no single approval order, or need authority
   across operators that this plan doesn't grant.
3. **Nothing else points at the queue** (Sections [2](../plan.md#2-goals-and-non-goals), [5.16](../plan.md#516-the-durable-scheduler), [7](../plan.md#7-review-policy), and [11](../plan.md#11-roadmap-build-order-and-coordination)).
   Non-Goal 1 and Section [5.16](../plan.md#516-the-durable-scheduler) drop their pointers to it. The gap after
   the ready card stays named and uncommitted. Phase 2 no longer lists the
   queue.

Rejected: a first version that lands only Freeside-published PRs beside
the skill, which two council rounds made safe but which kept two landers
ordering their own approvals; dividing PRs between the landers or sharing
the skill's lock, each of which patches that split rather than removing
it; naming one daemon the repository's lander in the Landing Record,
because trusting a lander across operators is the multi-user decision
itself; and a separate lander project, which meets the same authority
question at a cost one owner starting batches doesn't justify.

Nothing was built, so nothing is removed.

(Owner decision of 2026-12-10;
the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-10-1030-withdraw-landing-queue.md).)

## Revision 154 ("External Harnesses Submit Through a Scoped Device"):

1. **A `submit_only` device scope** (Section [5.14](../plan.md#514-client-synchronization-and-conversations), Devices, Commands, and Caches).
   The daemon host fixes a device's scope when it mints the pairing code,
   and the pairing request can't change it. A `submit_only` credential is
   accepted only on the revision read and on a `submit_task` command.
   Everything else refuses it by default, its own revocation and
   notification deliveries included. The accepting transaction rechecks the
   scope, and a missing or unrecognized scope grants nothing. The revision
   read names each served project's repository. On a Mac the token lives
   only in the login keychain, which the cordon denies a cordoned run.
2. **A `submit_only` submission may carry task lines** (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Admitted Agents).
   The device is the operator's, paired from the daemon host, and admission
   still refuses any line it wouldn't admit from another device.
3. **Duplicate refusal is opt-in** (Sections [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts) and [5.14](../plan.md#514-client-synchronization-and-conversations), test 17).
   A fresh `command_id` still means new work by default. A submission that
   asks for refusal gets HTTP 409 naming the unfinished task that already
   holds its source, and nothing is created.
4. **External-harness submission and `skills/`** (Section [11](../plan.md#11-roadmap-build-order-and-coordination), External-Harness Submission).
   Tracker #4499 carries the work. Skills that people install into external
   harnesses live in the top-level `skills/` directory, licensed under CC
   BY-SA 4.0 as an exception to the AGPL grant; ADR 0001 records the
   amendment.
5. **The owner accepts the `submit_only` residual** (Section [14](../plan.md#14-risks)).
   Any process that can read the token can submit tasks as that device and
   choose their task lines, including code a cordoned run plants for an
   unconfined session to run later.

Rejected: SSH from each machine to the daemon host, which would put a full
login key on an extra host, and a local-only `freesided submit` path
(#4494), which fails whenever a session runs on another machine; keeping
the skill in `free-skills`, which would tie that product-agnostic
collection to Freeside; leaving `skills/` under the AGPL grant; refusing
duplicates by default, which would change what the app and test 17 rely
on; and refusing task lines from a `submit_only` device.

Nothing in this revision is built yet: #4496, #4497, and #4498 build it.

(Owner decisions of 2026-12-10;
the owner accepts the revision by merging its pull request; #4495;
[decision note](../../devlog/2026-12-10-1149-external-harness-submission.md).)

## Revision 155 ("Every Role and Judgment Call on Any Eligible Host"):

1. **Every role's cordoned launch goes to any eligible host** (Sections
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned Runs and Execution Hosts; [10](../plan.md#10-operations-and-onboarding); and [11](../plan.md#11-roadmap-build-order-and-coordination)).
   The specifier, the researcher, the reviewer, and the shadow reviewer
   join the implementer, the remediator, and cordoned checks, with no
   preference for the daemon's host. This supersedes decision 14 of
   revision 94's [note](../../devlog/2026-10-22-1042-execution-hosts.md), which kept
   review launches on the daemon's host in the first increment, and
   revisits decision 6 of revision 150's
   [note](../../devlog/2026-12-09-0934-cordon-every-role.md), which kept the newly
   cordoned roles there until fleet placement was scheduled. Warded
   launches stay on the daemon's host.
2. **Import, publication, credential probes, every forge credential, and
   every durable record stay the daemon's** (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Execution
   Hosts). None of them moves to a host, and none is ever placed. Item 7
   forces one exception, named below.
3. **A judgment call may run on any eligible host** (Sections [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Roles
   and Launch Shapes, and [5.13](../plan.md#513-deterministic-components-judgment-calls-and-the-effect-registry)).
   Its answer is validated on the daemon's host, as every answer is.
4. **What a host returns is untrusted input, validated on the daemon's
   host** (Sections [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes) and [7](../plan.md#7-review-policy)): a specification, a research report,
   review findings, and a judgment answer, each by the gate that checks it
   today. Validation can't tell an honest output from a well-formed
   dishonest one, so a host's output is trusted as far as the host is.
5. **No placement rule separates a review from its candidate's writers**
   (Sections [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), [7](../plan.md#7-review-policy), and [14](../plan.md#14-risks)). A reviewer may run on the host that
   wrote its candidate. Section [14](../plan.md#14-risks) names this the shared-host review
   residual. The project's CI and the owner's review stay the independent
   checks. The decision weighed a poisoned shared cache. Review of this
   revision found two more things a rule would block, which Section [14](../plan.md#14-risks)
   now states and the owner has yet to weigh: one compromised host
   supplying both a candidate's checks and its review, and an uncordoned
   writer planting what its own candidate's review later runs on that
   host. An uncordoned run can also reach another candidate's review that
   runs beside it.
6. **Providers are swappable wherever a role runs** (Sections [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency) and
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes)). Placement names no provider. A Claude token and a Codex launch's
   access-only file travel with each launch, so Freeside stores no provider
   credential on an extra host. Each harness still runs cordoned only on
   its own conformance record.
7. **The owner signs the one Antigravity account in on each host**
   (Sections [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A Sign-In the CLI Holds, and [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Host
   states), at its console, into a home Freeside owns there. The daemon
   still never reads, refreshes, copies, stages, or substitutes it. A
   missing or lapsed sign-in closes a host to Antigravity launches only.
   The account stays one identity, with no pool and no routing across
   accounts. Held: Antigravity stays in a ward on the daemon's host until
   #4394 reports and a cordoned launch passes conformance.
8. **The risks are restated for any host** (Section [14](../plan.md#14-risks)): execution host
   trust, the specifier, researcher, and reviewer residuals, wardless
   roles, and Antigravity's sign-in.

Planning defaults, which the owner didn't decide and may change at review:
the four newly placed roles go to the least loaded eligible host, while
starting at the host that holds the task's worktree stays a rule for
writers and checks; the daemon's host stays able to run every call, and
placement falls back to it, so no call waits for the fleet; nothing moves
a running call, and a call lost with its host fails like any failed call
and returns its site's fail-safe; a call on an extra host runs under the
cordon, with the same launch shape and per-build proof, and takes no place
in that host's cordoned count; an extra host takes a harness's call
launches only while its current proof shows that harness's administrator
policy file absent, and the daemon's host keeps its residual until #1424
settles it; and the Codex rule is stated although whether a run's commands
can read the access-only file is unmeasured until #4394 reports, and
returns to the owner if the spike finds no rule that keeps it from them.

Consequences chosen while writing, also the owner's to confirm: the check
that a host's Antigravity sign-in is current can run only on that host, so
it is the one credential check that leaves the daemon's host; a missing or
lapsed sign-in, and an administrator policy file, each close a host to one
kind of launch and leave it open to the rest; a lost host's specification,
research, and review launches are recovered as a writer's are; and how an
enrollment's generations, standing approval, and lease record a sign-in
per host is left open for its unit, since today's rules read as one
sign-in superseding every host's runs. Nothing but the owner's statement
at each sign-in shows that every host holds the same Antigravity account.

Rejected: a rule that keeps each review off the hosts that wrote and
checked its candidate, which blocks the three things item 5 names but not a
candidate steering its own reviewer, and which the owner may still choose
at review. A narrower rule, no review on a host that honors the Simulator
or desktop-control setting, would block what an uncordoned run can reach,
but on a fleet where every extra host holds an uncordoned proof it sends
every review back to the daemon's host. Also rejected: keeping judgment calls on the daemon's host, for which the owner
saw no reason; carrying an Antigravity sign-in from the daemon's host to
each extra host, which would have the daemon copy a credential it never
touches; and a Codex store on each host, which would put a refresh token
there when an access-only file can travel with the launch.

Nothing in this revision is built yet. Its units are still to be filed,
and they follow #4419, #4420, and #4422, which cordon these roles on the
daemon's host.

(Owner decisions of 2026-12-09; planned in #4395;
the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-10-1220-place-every-role-on-any-host.md).)

## Revision 156 ("A Delegated Proof Session Lands Its Crash Kill"):

1. **The one-run delegation also covers killing the `prod` daemon with
   `KILL`** (Section [10](../plan.md#10-operations-and-onboarding), Environments),
   by the same fixed pattern as the `TERM` kill: only the daemon launchd
   started, and only when exactly one process matches. The grant stays
   one run long, in the owner's own words in that run's session, enforced
   by the owner's harness permission rules, and closed. A kill by process
   ID stays outside it.
2. **The `KILL` is for a crash step only** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments). The session uses it
   only for a crash step the proof's contract names, which a permission
   rule can't check, so the session checks it. Every other restart still
   uses `TERM`. Under a grant, the crash kill stops being a timed ask to
   the operator; it falls back to one when there is no grant, when the
   harness refuses the line, or when the pattern doesn't match exactly one
   process.
3. **The grant's phrase changes** from `Delegate prod lifecycle and run
   setup for this run` to `Delegate prod lifecycle, crash kill, and run
   setup for this run`, so a phrase an owner learned under revision 147
   doesn't silently grant the kill. Revision 139's and revision 147's
   phrases grant nothing.

Rejected: delegating an arbitrary `kill -9 <pid>`, which a permission rule
can't tell from a kill of any other process; `KILL` for every restart,
which turns an orderly shutdown into a crash for steps that don't test
one; keeping the timed cue to a person, which in the #3208 proof landed
the kill 72 minutes into the attempt; and keeping revision 147's phrase,
which would grant the kill to an owner who didn't ask for it.

(Owner decision of 2026-12-10, filing tracker #4507 from the 2026-12-09
exit-run automation review; #4504; the owner accepts the revision by
merging its pull request;
[decision note](../../devlog/2026-12-10-1417-delegate-prod-crash-kill.md).)

## Revision 157 ("Screen a Routed Reviewer's Kept Output on Read"):

1. **A routed reviewer's kept output is screened on read** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Writer
   Outcome Authority). When a client reads a routed reviewer's kept events
   and result, or the run's review timeline checks their availability, the
   daemon runs the same credential rules as the live view over both byte
   fields and withholds the whole collection as `unavailable` on a match,
   returning no match details. Existing rounds stored before this revision
   are covered with no migration, and the stored outcome and its
   collection-evidence digest stay unchanged.
2. **The reviewer residuals narrow** (Section [14](../plan.md#14-risks), Live view of
   a running writer or reviewer, and Antigravity's CLI-held sign-in). The
   kept copy is screened whole by the same rules, with no stored link to
   the live view, so a credential the rules match in the kept events or
   result never reaches clients from it. The best-effort limits remain:
   shapes no rule names, such as a Codex sign-in today, and raw-byte misses
   such as JSON-escaped tokens still pass.

Rejected: dropping the collection when the outcome is kept, which would
invalidate stored collection-evidence digests and leave existing rows
unscanned; storing a separate withheld flag beside the outcome, which adds
state for a deterministic check over bytes already decoded and digested on
read; and widening the credential rules to decode JSON escapes here.

(Planned in #4412; the owner accepts the revision by merging its pull
request;
[decision note](../../devlog/2026-12-10-2041-screen-kept-reviewer-output.md).)

## Revision 158 ("Operators Complete and Delete Tasks"):

1. **An operator can mark a task finished with `complete_task`** (Section
   [4](../plan.md#4-the-attention-model), Core Records). It records an
   `operator_completed` lifecycle fact, which displays as `finished` and is
   never a GitHub completion: no merged-PR or closed-issue record is made,
   so issue dependencies still read only GitHub's truth. A task that never
   started refuses it, and a manually completed task is never re-admitted
   (Section [5.11](../plan.md#511-github-integration-reconciliation-plus-intake)).
2. **An operator can soft-delete a task with `delete_task`** (Section
   [4](../plan.md#4-the-attention-model), Core Records). It records durable deletion
   state and removes no record. The task, and the runs, cards, deliveries,
   conversations, and schedules it owns, leave every projection, and a
   direct read of any of them answers 404 (Section
   [5.14](../plan.md#514-client-synchronization-and-conversations), Authority and
   Consistency). A deleted task never counts as an unfinished duplicate
   (Section [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts)).
3. **Teardown comes before the outcome** (Section
   [4](../plan.md#4-the-attention-model), Core Records; Section
   [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts)). On a task that
   holds WIP, both commands first request a `TaskCancellation`, in any
   phase that holds it, and the outcome commits only with the confirmed
   cancellation. Until then the task shows `completing` or `deleting`; on
   `failed_to_stop` the existing remedy applies, and abandonment ends the
   outcome without committing it. A task with no WIP gets the outcome at once. While
   one outcome is pending, the other command is refused.
4. **Items close with the outcome** (Section [4](../plan.md#4-the-attention-model),
   Phase 1 Item Types and Actions). A committed completion retires the
   task's open episode items, `ready_for_final_review` included, and leaves
   `effect_proposal` items alone; a committed delete supersedes every open
   item on the task, admitted `task_proposal` items included.
5. **GitHub still settles completion after either outcome** (Section
   [5.11](../plan.md#511-github-integration-reconciliation-plus-intake)). The daemon
   keeps watching the bound PR for completion facts only, so a later merge
   records GitHub's completion of the work unit that dependent tasks read,
   and the specification
   comment's claim releases under its existing rule.
6. **A confirmed delete releases the issue for re-intake** (Section
   [5.11](../plan.md#511-github-integration-reconciliation-plus-intake); Section
   [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts)). In one
   transaction it moves the intake occurrence to a terminal `released` state
   and retires the intake key, so the open labeled issue can start a new
   task. The deleted task keeps its ID and its old key stays readable.
7. **Both commands are operator-only** (Section
   [5.14](../plan.md#514-client-synchronization-and-conversations), Devices, Commands,
   and Caches). They carry `stop_task`'s bindings and rules, and a
   `submit_only` device is refused both by name.
8. **The rule that no request deletes tasks or changes a completion fact
   still holds** (Section [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts)).
   Soft-delete removes no record, and `operator_completed` adds a fact
   without changing an existing one.

Rejected: a hard purge of the task's rows, which breaks references and the
usage and audit ledgers and rules out a restore; recording a GitHub
completion for a manual one, which would tell dependent issues that work
merged when it didn't; hiding or finishing an active task before teardown
confirms, which would show an outcome while an agent may still be writing;
and closing the task's workflow the way the administrative
`freesided abandon` does, which would make a later GitHub merge unable to
record its completion.

Nothing in this revision is built yet. #4599 through #4604 build it and
start after this revision merges.

(Owner decision of 2026-12-10, filing tracker #4605; #4594; the owner
accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-10-2231-manual-completion-soft-delete.md).)

## Revision 159 ("Match Execution Hosts on Launcher Build"):

1. **An execution host matches the daemon on `launcher_build`, not `daemon_build`**
   (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Execution Hosts, and Section [10](../plan.md#10-operations-and-onboarding),
   Environments; revising revision 137). `launcher_build` is a deterministic
   hash of the host launcher's source closure, stamped into `freesided` beside
   `daemon_build`. A host stays eligible across daemon changes outside that
   closure, while any change inside it still closes the host to new launches as
   `other_build` until the fleet updates it once no launch is alive there.

Rejected: keeping exact `daemon_build` matching, which invalidated every
execution host on every daemon merge including test-only and non-launcher
changes; two-version protocol skew tolerance, which weakens the fail-closed
boundary; and narrowing the closure further by splitting `internal/domain` or
`internal/ward` here.

(Planned in #4614; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-11-0003-launcher-build.md).)

## Revision 160 ("Anchor Cordoned Verification Recipes to the Default Branch"):

1. **Cordoned verification reads its recipe from the default branch** (Sections
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Cordoned
   Verification; [5.8](../plan.md#58-control-plane-trust); [6](../plan.md#6-verification);
   [7](../plan.md#7-review-policy); and [10](../plan.md#10-operations-and-onboarding)). Whether or
   not a project has a project image, cordoned checks read the verification
   recipe from the daemon-observed default-branch commit that anchors each
   cycle (the cycle base, or the audited default-branch tip for a handoff merge
   check), rather than matching a per-digest approval in image policy. Each
   observed default-branch recipe digest is recorded once and counts while a
   stored project (enabled or not) or a flag-composed daemon's served project
   names that repository and branch: storage-level evidence and proof gates
   accept any such recorded digest (as they accept any stored project's
   explicitly approved recipe), while the engine accepts it only for a cordoned
   cycle of that repository and branch. Ward-mode verification and explicit
   image-policy approvals stay unchanged.
2. **Three edge cases and the hand-back base are fixed** (Sections
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   [7](../plan.md#7-review-policy), and [14](../plan.md#14-risks)). When the default-branch recipe
   at the cycle commit is absent, not a regular file, or over the size limit,
   verification stops cleanly without retrying, running checks, or publishing,
   naming the commit (an unparseable default-branch recipe instead fails
   verification with a parse refusal without running checks or publishing);
   feature-branch edits to the recipe or repository instructions are ignored in
   favor of the default-branch commit and flagged; a hand-back keeps the pull
   request's merge base once proven on the default branch, and when the default
   branch advances to a commit with a new recipe before handoff, the handoff
   check verifies the prospective merge under the audited tip's recipe without
   firing recipe divergence or a revoked-recipe hold, publishing on a re-entry
   cycle's in-place handoff and stopping at the publication gate in a
   rerunnable base-advanced block without publishing on a first publication;
   and in a private repository without branch protection, direct pushes to the
   default branch are accepted under the personal-leverage model.
3. **No-image projects serve alongside other projects** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Golden Agent
   and Project Images; absorbing #3825). A daemon may serve multiple no-image
   projects alongside image projects, refusing only to serve one repository
   both with and without a project image. The automatic move to cordoned mode
   still requires a parseable default-branch tip recipe with no `history`
   command, without waiting for its digest to match an explicit approval.

Rejected: keeping per-digest image-policy approval for cordoned checks, which
forced manual re-approval on every default-branch recipe edit even though
cordoned checks already run merged default-branch commands on the host;
re-anchoring hand-back cycles to the current tip instead of the verified merge
base; and bypassing the store's check-proof and artifact recipe gates for
cordoned runs.

(Owner decision of 2026-12-10; planned in #4612, absorbing #3825; the owner
accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-11-0618-default-branch-recipe-anchor.md).)

## Revision 161 ("A Reviewer's Live Read Runs in Its Own Container"):

1. **A reviewer's live read meets "the daemon pulls" by running as root
   inside the reviewer's own container** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Writer
   Outcome Authority). The read takes only a regular file and checks for a
   link at the file itself, but because the reviewer also runs as root in
   that container, it could replace a program the read runs, link a
   directory above the file, or swap the file after that check. Either way,
   the read reaches nothing outside the container and can return only what
   the reviewer could already print into its own output, its credential or
   home included, and every byte still passes the scan. The same argument
   covers an Antigravity reviewer's sign-in, so the invariant in Section
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency) holds and its
   wording (and the Antigravity row in Section [14](../plan.md#14-risks)) now says
   how. The writer's condition is unchanged, and the "daemon pulls" bullet
   now scopes its no-change, no-link, and no-credential terms to the writer,
   whose read meets them since #4414.
2. **The argument holds only while both the reviewer and its read run
   inside the reviewer's own container, with the reviewer as root and
   holding every privilege the read has**
   (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Writer Outcome Authority). Otherwise the read must run nothing the
   reviewer can change and follow no link at any path component.
3. **The reviewer's residual is recorded and owner-accepted** (Section
   [14](../plan.md#14-risks), Live view of a running writer or reviewer): a program
   the reviewer replaced, a directory it linked, or a file it swapped after
   the link check can change what the read returns, the reviewer's
   credential or home included, bounded to what the reviewer could already
   print and still screened by the scan.

Rejected: dropping the reviewer's root in all three review launches (Codex,
Claude, and Antigravity), a Tier A change that protects nothing new while
the reviewer already holds its credential and home in the container and can
print them into its own output; reusing the writer's read-only reader mount
(#4414) for the reviewer, which would close the swap and the link but,
like dropping root, protects nothing the reviewer couldn't already print
into its own output, at the cost of a Tier A change to every review
launch; and a host bind mount, which the ward refuses because it accepts
only named volumes.

(Owner decision of 2026-12-10, answering #4434's planning question; #4434;
the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-10-2157-reviewer-live-read-root.md).)

## Revision 162 ("Keep Cordoned Runs Across a Matching Update"):

1. **An update with the same launcher build doesn't wait for running cordoned
   writer launches** (Sections [5.2](../plan.md#52-the-daemon-and-its-supervisor),
   Update drain, and [10](../plan.md#10-operations-and-onboarding), Environments). When
   the new build's stamped `launcher_build` equals the running daemon's, the
   installer's drain wait leaves out running cordoned writer launches, on the
   daemon's host or an execution host, and swaps while they run; the new build
   collects them under the existing collect check. The records, recovery, and
   export of a cordoned run sit inside the launcher closure, so both builds
   read them with the same code. Reviews, uncordoned classes, ward runs,
   in-process work, and a launch past its run still hold the swap; a different
   or missing stamp waits for every launch, as before; `drain -force` and the
   execution pause are unchanged.

Rejected: skipping the wait for any changed build, which risks losing a run
whose records the new build reads differently; storing the exemption in the
drain record, since readiness is computed per query; and including reviews or
uncordoned runs, which the collect check doesn't cover.

(Planned in #4636; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-11-0941-cordoned-runs-outlive-update.md).)

## Revision 163 ("Retire Ward, Project Images, and `macverify`"):

1. **Retire Ward, project images, and `macverify` (owner decision of
   2026-12-10, superseding revision 150 decision 1)** (Sections
   [1](../plan.md#1-what-freeside-is), [2](../plan.md#2-goals-and-non-goals)
   Goal 9, [3.1](../plan.md#31-autonomy-inside-the-boundary),
   [5.6](../plan.md#56-the-gauntlet-workspace-handoff-import-and-verification),
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   [5.8](../plan.md#58-control-plane-trust),
   [6](../plan.md#6-verification),
   [10](../plan.md#10-operations-and-onboarding),
   [11](../plan.md#11-roadmap-build-order-and-coordination),
   [14](../plan.md#14-risks), and
   [15](../plan.md#15-naming-and-references)). The OS-native cordon is the
   only built-in execution model; Ward VM execution, managed project images,
   agent bases, image upkeep, trusted warm build caches, and the `macverify`
   slot executor are retired. Verification is defined by cordoned host
   checks, the repository's CI, and the owner's merge on GitHub, with no
   local clean room. Enrolled Claude setup tokens move to a daemon-owned host
   directory that #4621 adds to the cordon's rule file and conformance suite,
   with the volume copy removed only after each generation's host copy matches
   its recorded digest on `prod` (#4622). Freeside's own project drops its project image (#4003), drops `history: true` and
   `app linux` from its local recipe with CI carrying them (#4616), and cuts
   `prod` over to cordoned mode (#4617). Removal follows tracker #4634's
   safety order; Ward-era code not yet deleted stays under revision
   162 (`092614618`, the last revision before this retirement) and gains
   nothing new.
2. **Accept `host_open` explicitly for every role and check (owner decision
   of 2026-12-10)** (Sections
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency) and
   [14](../plan.md#14-risks)). Every role and check of every task runs on the
   host's open network (`host_open`), which the owner accepts together with
   the repository's CI and the owner's GitHub merge gate under the
   personal-leverage model. `#3476` and `#3477` stay fenced as optional later
   hardening. Proving and enforcing `launchctl setenv` containment (`#3686`)
   is required before the `prod` cutover (`#4617`).
3. **Preserve six cheap structural VM seams (owner decision of 2026-12-10)**
   (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Retired Mechanisms, Preserved Seams, and Removal Order). Retain the VM
   runner class in the closed runner-class vocabulary (with stored records
   under any retired class remaining readable), keep execution mode as a
   decodable enum whose `ward` value still decodes for historical rows and
   `#3110` while admission refuses `ward` mode, route stage execution by a
   runner-class port map defaulting to the cordon, keep the verification room
   interface and placement isolation class, keep the capability/conformance
   vocabulary plus credential-mode and egress-profile fields on launch
   specifications (with no built-in backend proving the VM class or enforced
   egress), and keep image references nullable.
4. **Accept Claude-only review temporarily and prioritize cordoned
   Antigravity and Claude cross-review (owner decision of 2026-12-10)**
   (Sections
   [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)
   Admission and Antigravity, and [7](../plan.md#7-review-policy)).
   Claude-only review is accepted temporarily so Ward deletion is not
   blocked, visibly marked as a same-lineage pairing under revision 65 when
   Claude also writes; Codex review stops being served once Ward's credential
   store and review parsers are removed (`#4631`) until its deferred port off
   Ward; and cordoned Antigravity (Neon) and Claude cross-review on `#3937`,
   gated on `#4394`, comes first.
5. **A reviewer's live read meets "the daemon pulls" only by the strict
   rule (owner decision of 2026-12-11)** (Sections
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Writer
   Outcome Authority, and [14](../plan.md#14-risks)). Revision 161's argument, that a
   reviewer's live read is safe because it runs as root inside the
   reviewer's own container, holds only in a Ward review container. It
   covers the Ward reviewer's read until that read's removal unit lands and
   leaves the cordon-era text. Any other reviewer's read runs nothing the
   reviewer can change, follows no link at any path component, and never
   reads the run's credential or the reviewer's home, as revision 161's own
   revisit condition requires once a reviewer leaves its container. No
   cordoned reviewer has a live view yet.

Rejected: keeping two per-project execution modes (`cordoned` and `ward`) and
maintaining project images, agent bases, trusted build caches, and `macverify`
slots (live runs in `#3475` showed remaining warded stages costing up to
14.8 GB of ward VM memory and five specifier retries from concurrent ward
handoff failures `#4357`, and `#4003` showed project-image builds costing
about 27 minutes per input change and 61.1 minutes of build steps on `prod`
across four attempts for one admitted image); blocking Ward retirement on
host-side egress filtering (`#3477`); deleting every VM seam or keeping Ward
as dormant code; and blocking Ward deletion on porting Codex review off
Ward.

(Owner decisions of 2026-12-10, #4620, tracker #4634, and of 2026-12-11 for
decision 5, answering #4661's hand-back; the owner accepts the
revision by merging its pull request;
[decision note](../../devlog/2026-12-11-0129-retire-ward-and-images.md).)

## Revision 164 ("Authority-Only No-Image Onboarding"):

1. **No-image onboarding approves authority only and writes unset project
   settings** (Sections [5.5](../plan.md#55-the-ci-trust-boundary),
   [10](../plan.md#10-operations-and-onboarding), and [14](../plan.md#14-risks)). A
   no-image onboarding approval binds only authority fields (the trust profile
   digest, the GitHub App installation review, and the project's identity,
   repository, base ref, and sorted `allowed_paths`), never the commit SHA or
   `.freeside/verify.json`, because cordoned verification already reads the
   recipe from the default branch (revision 160). Reviews and approvals audit
   the live tip, re-reviews carry forward across tip and recipe movement when
   authority and stored settings match, and first approval writes unset
   `repository`, `allowed_paths`, `approved_recipe`, and `recipe_binding`
   (reading `.freeside/verify.json` from GitHub at the audited commit when
   `recipe_binding` is unset, or copying an unset `approved_recipe` from a
   stored `recipe_binding`) in the same write as the inactive profile, then
   writes `enabled: true` in its own write after profile activation so #4613's
   live pass never serves an unactivated project. Uncordoned settings (`simulator`, `desktop_control`)
   stay explicit `settings set` actions, `-allowed-path` keeps explicit
   declared-path validation with no `**` default, and image-project onboarding
   remains unchanged until Ward retirement (#4634).

Rejected: continuing to pin the commit and recipe digest in the no-image
approval digest after revision 160; defaulting `-allowed-path` to `**` (refused
by the explicit-paths gate); writing `enabled` before profile activation; and
changing image-project onboarding code scheduled for removal under #4634.

(Planned in #4615; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-11-2236-onboarding-authority-approval.md).)

## Revision 165 ("Collapse Deputy Configuration Onto Stored Settings"):

1. **The App-authority writer lock replaces the Ward rig lease as the deputy's
   bound on `prod`'s App directories** (Section
   [10](../plan.md#10-operations-and-onboarding), Environments: Prod, Dev, and
   Ephemeral). `freesided deputy` uses `prod`'s publication authority state
   and credentials directories only while it holds the App-authority
   single-writer lock, only from an `ephemeral` root, only when the installed
   `prod` daemon accepts every format this build writes, and only when a
   running `prod` reports that it executes nothing. The deputy takes no Ward
   rig lease, composes its driver from the root's stored instance and project
   settings through the same stored-execution path `prod` uses, and drops its
   start-time preflight, composition manifest, and `submit --require-composition`.
   `prod`'s pause watcher counts a held writer lock alongside any rig lease
   manifest as a running deputy, and `prod` keeps its rig-lease check until
   `#4630` prunes `prelaunch` and `rig`.

Rejected: keeping a rig-lease stub for App-authority exclusion, keeping the
deputy's `settings.json` composition path beside stored settings, and pruning
`prelaunch`, `rig`, and `-prod-app-authority` in the same change (`#4630`).

(Owner-assigned #4618, unblocking #4630; the owner accepts the revision by
merging its pull request;
[decision note](../../devlog/2026-12-11-1615-deputy-stored-settings.md).)

## Revision 166 ("Compare A Failed Check With Its Base"):

1. **A merge verification failure that the target tip alone reproduces is not
   a handoff conflict** (Sections [7](../plan.md#7-review-policy) and
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Cordoned Verification). After a cordoned check's command exits with a
   failure, the host runs that command once more on the cycle's base commit,
   in the place it already holds, and the card says what that run showed. The
   result is evidence only: the candidate still fails, and the publication
   gate never sees it. At the handoff check it also decides one thing: when
   the same command fails on the tip without the candidate, no remediation
   starts and the run ends in `publish_blocked`, because an agent can't fix
   there what its change didn't break. When the tip passes, or there is no
   comparison, the remediation starts as before.

Rejected: letting a base failure excuse the candidate's, which would publish
a head no check passed; comparing a stall, a timeout, or a lost check, which
reruns the slowest failures for the weakest evidence; and naming the host or
the default branch as the cause, which one run on one host can't tell apart.

(Planned in #4713; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-12-1008-base-commit-comparison.md).)

## Revision 167 ("Let An Extra Host Run CI"):

1. **An extra execution host may also be a self-hosted Actions runner for a
   managed repository, for limited use** (Sections
   [5.5](../plan.md#55-the-ci-trust-boundary), CI Runners on Execution Hosts, and
   [14](../plan.md#14-risks)). The runner uses its own standard
   account, never the run account. Outside forks wait for the owner's
   approval, and the repository's workflows send only approved pull requests,
   handed-back ones being reworked, and default-branch pushes there. The
   trust profile records the acceptance. This narrows revision 137's
   prohibition, which still holds for the daemon's host and for every host's
   run account.
2. **The owner accepts that workflow routing isn't a wall** (Section
   [14](../plan.md#14-risks)). Code from any branch of the repository, whoever or
   whatever wrote it, can run on that host, as the runner's account, before
   the owner reviews it.

Rejected: taking the runners off the execution hosts, because GitHub's hosted
macOS queue held up approved pull requests; and holding every workflow edit
Freeside makes, because the owner chose to let those publish (revision 118).

(Owner decision, 2026-12-14, during the #4617 cutover; the owner accepts the
revision by merging its pull request;
[decision note](../../devlog/2026-12-14-1025-ci-runners-on-extra-hosts.md).)

## Revision 168 ("A1 Taper Replaces The Signet Mark"):

1. **The mark is A1 Taper** (Section [15](../plan.md#15-naming-and-references), Visual
   Identity): a legible F on a pointed spindle, ringed by a tapered orbit that
   ends in a satellite. It replaces the signet box in the plan and the key the
   app shipped, on the Mac and iPhone icons, the development icon, and the Mac
   menu bar. The rule that the letter is only implied goes with them. The rule
   that identity assets never depict the agent stays.

Rejected: the original key, Latchkey, Daybreak 2, the other spindle cuts, and
the spindle as an i. The name, typography, interface palette, and status
behavior don't change.

(Owner decision, 2026-12-14, #4739; the owner accepts the revision by merging
its pull request; [decision note](../../devlog/2026-12-14-1331-a1-taper-mark.md).)

## Revision 169 ("Optional Usage Pool Launch Caps"):

1. **New pools allow unlimited launches.** Existing caps stand. Every stage
   still counts against its pool, and judgment calls keep a separate finite
   limit per site. Operators remain responsible for provider limits.

(Owner decision, 2026-12-15, #4780; the owner accepts the revision by merging
its pull request; [decision note](../../devlog/2026-12-15-1233-unlimited-pool-launches.md).)

## Revision 170 ("Publication Checks CI Privilege Limits"):

1. **Publication checks the profile's limits, not the workflow files**
   (Section [5.5](../plan.md#55-the-ci-trust-boundary)). A default-branch workflow
   change that stays inside every limit publishes with no profile review.
   Four narrow checks replace the digest where a limit can't say what the
   owner accepted: a platform `dynamic/` workflow turned on, an environment
   change while environment secrets are allowed, an unreviewed runner while
   self-hosted CI is allowed, and a newly required ruleset workflow. The
   limits now cover every job a Freeside branch can start, including `push`,
   `create`, deployments, and `workflow_run`. A refusal names the limit, the workflow
   and job or the setting, and the commit. `workflow_audit_digest` now names
   the audit the owner reviewed, so no stored profile needs re-approval.
2. **The `issue_comment` and `issues` sets keep their content digests.**
   Whether those workflows act on Freeside's text is a property of their
   scripts, which no limit describes.

Rejected: accepting only workflow changes a merged Freeside pull request
carried (#3140's acceptance half), because most CI changes come from
sessions the owner runs by hand, and the default branch can't freeze for
Freeside.

(Owner decision, 2026-12-15, #4790; the owner accepts the revision by merging
its pull request; [decision note](../../devlog/2026-12-15-1706-ci-privilege-limits.md).)

## Revision 171 ("End Active Work When the Pull Request Closes"):

1. **PR closure ends the current task after teardown.** Only the existing
   completion gate grants credit for a verified merge.

(Owner decision, 2026-12-16, #4805, accepted on merge.
[Decision note](../../devlog/2026-12-16-0918-closed-pr-lifecycle.md).)

## Revision 172 ("Antigravity Signs In per Host"):

1. **A sign-in, its approval, and its home's lease belong to one host**
   (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency), A home per
   host). The enrollment, usage pool, pool cap, and model catalog stay the
   account's. Signing in again, withdrawing, or losing a sign-in on one host
   leaves every other host's runs valid. Admission runs a launch on the host
   its sign-in names.
2. **One check decides use and recovery:** the exact host and sign-in, a live
   approval for the kind of call, no integrity mark, and no recorded lapse.
   Starting a sign-in ends that host's approval. Withdrawing ends every
   host's, unless the owner names one.
3. **Holds survive a restart.** A run's hold on a home may name no end, and
   then ends only when the run's end is proved.
4. **A sign-in from before this revision authorizes nothing.** It migrates
   with no host and stays readable, and the owner signs in and approves again.
5. **Each usage sample uses one eligible host:** the daemon's, else the
   lowest id.
6. **The spike's result replaces the wait for it.** #4394 reported, so #4638's
   cordoned conformance is the one thing that still holds Antigravity
   launches.

Rejected: an enrollment per host, which would split one account's quota; and
assigning a stored sign-in to the daemon's host, because the old record
doesn't show which home it wrote in a way the new check can trust.

(Contract #4720, 2026-12-16, which the owner approved splitting from #4638;
the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-16-2200-antigravity-sign-in-per-host.md).)

## Revision 173 ("Optional Signed Distribution Before APNs"):

1. **Signed distribution no longer waits for APNs** (Section
   [10](../plan.md#10-operations-and-onboarding)). Revision 26 tied the paid Apple
   Developer Program to Phase 2's APNs. A publisher may now use it earlier, for
   Developer ID signing and notarization. APNs stays in Phase 2. The source
   installer stays the primary path, with free provisioning as its default, and
   nobody needs a paid account to build, run, or download Freeside.
2. **One signed feed has two channels,** `stable` and `main` (canary). Each
   carries the Mac bundle with its daemon, and the execution-host launcher.
3. **The operator starts an in-app update; the app and launchd carry it out**
   (Sections [5.2](../plan.md#52-the-daemon-and-its-supervisor) and
   [10](../plan.md#10-operations-and-onboarding)). This adds a production lifecycle path
   that no proof delegation covers. The daemon still never replaces itself.
4. **A root-owned applier may replace a host's launcher** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Execution
   Hosts). Until now only the fleet repository could. The applier trusts the
   launcher's own Apple signature, notarization, and signed sequence, never the
   feed. Hosts follow a control plane that has already reopened.
5. **Recovery has two limits.** A checkpointed update that never reopened may
   restore its bundle and database, as revision 116 set. A host may restore its
   one prior launcher only after a failed local hello immediately after the
   swap. That is a new, narrow exception to the no-downgrade rule.

Still the owner's to decide: who distributes releases, and who holds the
signing keys. No signed release exists until both are recorded.

Rejected: keeping paid membership tied to APNs; a second, Freeside-specific
signature for host launchers; updating hosts before the control plane; and
restoring old data after the new build has lifted the drain.

(Owner; contract #4859, 2026-12-17, following the owner's decisions of
2026-12-10 on tracker #3113; the owner accepts the revision by merging its pull
request;
[decision note](../../devlog/2026-12-17-0827-optional-signed-distribution.md).)

## Revision 174 ("Keep Cordoned Runs Only Across a Matching Intent Format"):

1. **An update leaves cordoned writer launches running only when the launcher
   build and the stage intent format both match** (Sections
   [5.2](../plan.md#52-the-daemon-and-its-supervisor), Update drain, and
   [10](../plan.md#10-operations-and-onboarding), Optional Signed Distribution and
   Environments; narrows revisions 162 and 173).
   The new build must read the stage driver's record of a run it keeps, and
   that record's format lies outside the launcher build. A missing stamp, or a
   daemon too old to compare both, waits for every launch.

Rejected: adding the stage driver to the launcher build, which would make
every execution host update on unrelated stage changes.

(Planned in #4664; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-17-0823-intent-format-stamp.md).)

## Revision 175 ("Complete a Rebase onto a Newer Target Commit"):

1. **A merge of an unchanged rebase onto a newer target-branch commit completes
   the task without a new review** (Sections
   [5.18](../plan.md#518-the-world-model-post-merge-recompute-and-frontier-projection)
   and [7](../plan.md#7-review-policy)). Until now only a rebase onto the reviewed base
   did, so a pull request that waited behind another merge never completed.
   The daemon finds the newer base on the target branch's own first-parent
   line, from a fetch it makes itself, and compares the pull request's commits
   one by one.
2. **The exception is for completion only.** It earns no review, readiness,
   verification, publication, or approval, and it applies only while the
   latest review is clean and covers the published head.

Rejected: trusting the rebased head's own parent as the new base, which would
let anyone who can push hide commits beneath it; comparing final trees only,
which hides an edit a later commit undoes; and a new review, which can't
finish before the merge it is needed for.

(Planned in #4807; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-17-1053-rebase-onto-newer-base.md).)

## Revision 176 ("Adopt Proven Vendor CLI Updates Under an Owner Policy"):

1. **The owner of a local `prod` may let the daemon adopt a newer Claude or
   Codex CLI build without a command** (Section
   [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes), Unattended
   CLI Updates). The setting is off by default, names each CLI, and covers only
   the daemon's own host. Until now only the owner could change a pin.
2. **The daemon proves a build before it replaces a working pin**, and proves
   it again after the restart, before new work starts.
3. **The daemon may restart itself for such an update, and only for that**
   (Section [10](../plan.md#10-operations-and-onboarding), Environments).

Rejected: re-pinning at start, which would trust whatever an updater
installed before anything proved it; and adopting on a signature alone, which
also covers an old release.

(Planned in #4833; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-17-1240-adopt-proven-cli-updates.md).)

## Revision 177 ("Prioritize Cordoned Implementation and Review"):

1. **Codex and Antigravity advance together** (Section [11](../plan.md#11-roadmap-build-order-and-coordination)).
   This supersedes the Codex scheduling decisions in revisions 99 and 163.
   Ward retirement can still interrupt Ward-dependent review.
2. **Antigravity writer development can overlap the review proof.** This
   changes revision 146's start order. The proof and owner approval still
   gate live use (Section [5.4](../plan.md#54-credential-modes-egress-profiles-and-concurrency)).

(Owner decision, 2026-12-17,
[decision note](../../devlog/2026-12-17-1703-cordoned-provider-priorities.md).)

## Revision 178 ("Leave a Claimed Issue Alone"):

1. **The daemon doesn't take an issue that someone else already claims**
   (Sections [5.11](../plan.md#511-github-integration-reconciliation-plus-intake) and
   [5.12](../plan.md#512-workflow-definition-initiators-and-artifacts)). It refuses a submission of the
   issue's bare URL, and label intake waits until the claim ends. When it
   can't read the claims, it refuses or waits too. This reverses the part of
   revision 119 that had the daemon never read a claim.
2. **A claim can only delay work.** It grants nothing, it doesn't stop work
   already accepted, and only a claim from the repository's owner, a member, a
   collaborator, or the project's own Freeside App counts.

(Planned in #4852; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-23-1454-leave-claimed-issues-alone.md).)

## Revision 179 ("Hold a Task Until Its Prerequisites Merge"):

1. **A submission may name the issues it builds on.** The daemon accepts the
   task at once and starts nothing until each of them has merged (Section
   [5.18](../plan.md#518-the-world-model-post-merge-recompute-and-frontier-projection)). Until now a submission had to wait outside Freeside.
2. **Only a merge clears a prerequisite**: a Freeside task for the issue that
   a merge completed, or an issue that GitHub shows a merge closed. Closing
   the issue by hand clears nothing.
3. **A waiting task takes no WIP slot** (Section [4](../plan.md#4-the-attention-model), Lifecycle Rules), so
   it can't keep its own prerequisite from starting.

Rejected: refusing the submission until the issues merge, which keeps the
wait outside Freeside; and starting the specifier early, which would plan
against a base that lacks the prerequisite.

(Planned in #4974; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-23-1523-hold-until-prerequisites-merge.md).)

## Revision 180 ("Hand Over Local Updates and Reuse Janitor Tokens"):

1. **Handover replaces drain-wait as the default local update model**
   (Sections [5.2](../plan.md#52-the-daemon-and-its-supervisor), Update drain, and
   [10](../plan.md#10-operations-and-onboarding), Optional Signed Distribution and
   Environments; revising revisions 116, 162, and 174; tracked in #5028 and
   #5029). Local updates hand eligible running cordoned writers and eligible
   cordoned reviews on the daemon's host over to the replacement build through
   versioned records and controls rather than waiting for them or gating
   handover on exact equality of both build stamps; drain-wait remains the
   fallback when compatibility is unknown or broken, for non-handoverable
   launches, and for remote execution-host launches when the launcher build
   changes; forced update stays explicit, and remote execution-host matching
   rules stay unchanged.
2. **Post-start writer collection authenticates the launch-time rendered
   prompt** (Section [5.7](../plan.md#57-runners-the-cordon-handoff-gate-and-operating-modes),
   Writer Outcome Authority; tracked in #5028). Once a cordoned writer launch
   has actually started, collection through export, pending import, and commit
   authenticates the prompt bound to that launch rather than re-rendering with
   the replacement build's template, while unstarted attempts and relaunches
   keep current admission, policy, and prompt checks.
3. **Interruptible daemon-side work exits promptly during a local update
   drain** (Sections [5.2](../plan.md#52-the-daemon-and-its-supervisor), Update drain,
   and [10](../plan.md#10-operations-and-onboarding), Optional Signed Distribution and
   Environments; tracked in #5029). Verification waits and host checks run
   again cleanly, background probes repeat, and publication resumes
   idempotently from durable intent (Section
   [5.9](../plan.md#59-durability-effectively-once)) without duplicating external
   effects or losing agent work or completed reviews; credential mutation
   leases, CLI sign-in leases, janitor pre-swap quiesce, and launches that
   cannot hand over still hold the swap.
4. **The installation janitor reuses its `metadata: read` token in memory,
   bounds outstanding token exposure durably across crashes and rollback, and
   quiesces before swap readiness** (Section
   [10](../plan.md#10-operations-and-onboarding), GitHub App Agent Identity; revising
   the 2026-10-13 and 2026-10-14 janitor-hold decisions; tracked in #5027).
   Reuse preserves pre-token checks, minimum read scope, complete pagination,
   and the memory-only credential boundary without extending stale grant
   authority; planned updates stop new passes, settle active ones, and revoke
   idle tokens before reporting ready, and a single transient fault no longer
   locks out production execution while runaway unrevoked token creation stays
   strictly bounded.

Rejected: waiting out compatible runs or checkpoint-and-resuming agent
sessions across updates; keeping exact source-stamp or template re-rendering
equality as the handover test; preserving interrupted verification checks
instead of re-running them cleanly; and keeping single-strike 69-minute
janitor lockouts or per-pass mint-and-revoke churn.

(Owner decisions, 2026-12-24; tracked in #5025 and #5032; the owner accepts
the revision by merging its pull request;
[decision note](../../devlog/2026-12-24-0108-handover-updates-and-janitor-reuse.md).)

## Revision 181 ("Prove Execution Readiness Before Lifting an Update Drain"):

1. **A checkpointed update holds the update drain until execution readiness
   is proven** (Sections [5.2](../plan.md#52-the-daemon-and-its-supervisor), Update
   drain, and [10](../plan.md#10-operations-and-onboarding), Optional Signed Distribution
   and Environments). On a v2 checkpointed update, the new build keeps HTTP,
   the control socket, background loops, kept-run collection, and review
   collection closed until host checks, driver composition, and cordoned
   conformance pass, and refuses driverless fallback when the replaced daemon
   executed. Ordinary restarts outside a checkpointed update still serve
   clients during start-up checks.
2. **Rollback preserves late pre-migration writes and unresolved mint holds.**
   Under the daemon lock and before opening the store, the new build seals one
   final pre-migration database copy, and `undo-update` preserves unresolved
   mint holds recorded by a failed candidate without migrating the restored
   schema. Stopped-daemon database commands
   refuse direct access while update recovery is pending.
3. **Once the drain lifts, nothing is restored.** The single post-check drain
   lift remains the irreversible commit boundary, and legacy v1 checkpoints
   keep their existing recovery path for upgrades from older builds.

Rejected: lifting the drain before start-up checks on a checkpointed update,
which stranded an executing deployment on a non-executing build after failed
host checks, composition, or conformance; rolling back after serving client
writes, which would lose operator decisions; and migrating the restored
database schema during undo to absorb candidate tables.

(Planned in #5017; the owner accepts the revision by merging its pull request;
[decision note](../../devlog/2026-12-24-0800-prove-execution-readiness-before-lifting-update-drain.md).)

## Revision 182 ("Delegate Landing and Merge Cleanup Separately"):

1. **Build two opt-in [Automations](../plan.md#520-automations)** under
   [ADR 0005](../decisions/0005-repository-landing-and-cleanup.md), superseding
   [revision 153](#revision-153-freeside-builds-no-lander).
   One designated installation per duty can integrate human-approved PRs
   or reconcile verified merges. Today's procedures remain in force until
   separate owner handovers.

(Owner decision on merge of the #5076 plan revision.
[Decision note](../../devlog/2026-12-27-0557-automation-plan.md).)
