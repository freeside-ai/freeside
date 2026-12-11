---
title: Freeside Project Plan
revision: 161
status: active
updated: 2026-12-11
---

# Freeside

**Project charter and implementation specification.** This plan defines
Freeside, its required behavior, and the order we will build it in.

Read it in this order:

- Sections [1](#1-what-freeside-is)–[4](#4-the-attention-model) define the product, its goals, and its human-attention model.
- Section [5](#5-architecture) defines the architecture and its binding contracts.
- Sections [6](#6-verification)–[10](#10-operations-and-onboarding) define verification, review, telemetry, comprehension, and
  operations.
- Sections [11](#11-roadmap-build-order-and-coordination)–[12](#12-exit-criteria-definitions) define the roadmap and exit criteria.
- Sections [13](#13-decisions-log)–[15](#15-naming-and-references) record current decisions, risks, and naming.

The default-branch commit digest identifies the plan of record (Section [5.8](#58-control-plane-trust)).
`revision` is only a human label. It changes when Section [9](#9-comprehension) classifies a change
as material. Section [13](#13-decisions-log) records the current revision, and its linked history
records every revision. PR bodies and decision notes explain what changed and
why.

## Contents

- [1. What Freeside Is](#1-what-freeside-is)
  - [Vocabulary](#vocabulary)
  - [The End-to-End Workflow](#the-end-to-end-workflow)
- [2. Goals and Non-Goals](#2-goals-and-non-goals)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [3. Operating Principles](#3-operating-principles)
  - [3.1 Autonomy Inside the Ward](#31-autonomy-inside-the-ward)
  - [3.2 The Interruption Budget](#32-the-interruption-budget)
  - [3.3 Portability](#33-portability)
  - [3.4 Simplicity](#34-simplicity)
  - [3.5 Oversight](#35-oversight)
- [4. The Attention Model](#4-the-attention-model)
  - [Core Records](#core-records)
  - [Phase 1 Item Types and Actions](#phase-1-item-types-and-actions)
  - [Lifecycle Rules](#lifecycle-rules)
- [5. Architecture](#5-architecture)
  - [5.1 Overview](#51-overview)
  - [5.2 The Daemon and Its Supervisor](#52-the-daemon-and-its-supervisor)
  - [5.3 Execution: StageDriver and ReviewSource](#53-execution-stagedriver-and-reviewsource)
  - [5.4 Credential Modes, Egress Profiles, and Concurrency](#54-credential-modes-egress-profiles-and-concurrency)
    - [Machine Capacity](#machine-capacity)
    - [Admitted Agents](#admitted-agents)
    - [The Stage Owns the Launch](#the-stage-owns-the-launch)
    - [Roles and Launch Shapes](#roles-and-launch-shapes)
    - [Admission](#admission)
    - [Multi-Subscription per Provider](#multi-subscription-per-provider)
    - [Antigravity: A Sign-In the CLI Holds](#antigravity-a-sign-in-the-cli-holds)
    - [Observation, Never Authority](#observation-never-authority)
  - [5.5 The CI Trust Boundary](#55-the-ci-trust-boundary)
  - [5.6 The Gauntlet: Workspace Handoff, Import, and Clean Verification](#56-the-gauntlet-workspace-handoff-import-and-clean-verification)
  - [5.7 The Ward: Runners, Handoff Gate, and Operating Modes](#57-the-ward-runners-handoff-gate-and-operating-modes)
    - [The First Ward Gate](#the-first-ward-gate)
    - [Writer Outcome Authority](#writer-outcome-authority)
    - [Golden Agent and Project Images](#golden-agent-and-project-images)
    - [Cordoned Runs: Agent Roles on the Host](#cordoned-runs-agent-roles-on-the-host)
    - [macOS Execution: Linux-First Cores and a Credential-Free Verifier](#macos-execution-linux-first-cores-and-a-credential-free-verifier)
    - [Cordoned Verification: Checks on a Host](#cordoned-verification-checks-on-a-host)
    - [Operating Modes](#operating-modes)
    - [Execution Hosts](#execution-hosts)
  - [5.8 Control-Plane Trust](#58-control-plane-trust)
  - [5.9 Durability: Effectively Once](#59-durability-effectively-once)
  - [5.10 Coherent Backup: Encrypted Checkpoints](#510-coherent-backup-encrypted-checkpoints)
  - [5.11 GitHub Integration: Reconciliation plus Intake](#511-github-integration-reconciliation-plus-intake)
    - [The Specification Comment](#the-specification-comment)
  - [5.12 Workflow Definition, Initiators, and Artifacts](#512-workflow-definition-initiators-and-artifacts)
  - [5.13 Deterministic Components, Judgment Calls, and the Effect Registry](#513-deterministic-components-judgment-calls-and-the-effect-registry)
    - [Daemon Judgment Calls](#daemon-judgment-calls)
    - [Specifier Triage](#specifier-triage)
    - [The Closed Effect Registry](#the-closed-effect-registry)
  - [5.14 Client Synchronization and Conversations](#514-client-synchronization-and-conversations)
    - [Authority and Consistency](#authority-and-consistency)
    - [Revision, Epoch, and Cache Semantics](#revision-epoch-and-cache-semantics)
    - [Devices, Commands, and Caches](#devices-commands-and-caches)
    - [Conversations and Discuss](#conversations-and-discuss)
    - [Permanent Phase 1A Sync and Device Tests](#permanent-phase-1a-sync-and-device-tests)
  - [5.15 Evidence and Images](#515-evidence-and-images)
  - [5.16 The Durable Scheduler](#516-the-durable-scheduler)
  - [5.17 Follow-Up Issue Filing](#517-follow-up-issue-filing)
  - [5.18 The World Model: Post-Merge Recompute and Frontier Projection](#518-the-world-model-post-merge-recompute-and-frontier-projection)
  - [5.19 Deferred Subsystems: Provisional Contracts](#519-deferred-subsystems-provisional-contracts)
    - [Scoped Consent Grants (Deferred past 1B)](#scoped-consent-grants-deferred-past-1b)
    - [External Findings Ingestion (Deferred)](#external-findings-ingestion-deferred)
    - [Pre-Publication Adversarial Pass (Deferred)](#pre-publication-adversarial-pass-deferred)
    - [Landing Queue (Withdrawn)](#landing-queue-withdrawn)
    - [Managed Reachability Relay (Deferred, Unscheduled)](#managed-reachability-relay-deferred-unscheduled)
    - [Readiness Registry (Deferred)](#readiness-registry-deferred)
- [6. Verification](#6-verification)
  - [Trusted Build Caches](#trusted-build-caches)
  - [The Verification State Algebra](#the-verification-state-algebra)
- [7. Review Policy](#7-review-policy)
  - [The Pre-Publication Review Anchor](#the-pre-publication-review-anchor)
  - [Review Independence, Credibility, and Severity](#review-independence-credibility-and-severity)
  - [Finding Adjudication](#finding-adjudication)
  - [Review Drift](#review-drift)
- [8. Observability and Optimization Telemetry](#8-observability-and-optimization-telemetry)
- [9. Comprehension](#9-comprehension)
  - [Layering](#layering)
  - [Presentation per Item Type](#presentation-per-item-type)
  - [Summary Provenance](#summary-provenance)
  - [Measurement](#measurement)
  - [Document Change Discipline](#document-change-discipline)
- [10. Operations and Onboarding](#10-operations-and-onboarding)
  - [Environments: Prod, Dev, and Ephemeral](#environments-prod-dev-and-ephemeral)
  - [GitHub App Agent Identity](#github-app-agent-identity)
- [11. Roadmap, Build Order, and Coordination](#11-roadmap-build-order-and-coordination)
  - [The First Repository Is Deliberately Boring](#the-first-repository-is-deliberately-boring)
  - [Phase 1A: The Secure Publish Path, in Three Internal Exits](#phase-1a-the-secure-publish-path-in-three-internal-exits)
    - [Open-Source Publication, Accelerated](#open-source-publication-accelerated)
    - [1A.0: Control Plane with Fakes](#1a0-control-plane-with-fakes)
    - [1A.1: Secure Publication with a Fake Candidate](#1a1-secure-publication-with-a-fake-candidate)
    - [1A.2: Real Unattended Execution](#1a2-real-unattended-execution)
    - [Phase 1A Build Order](#phase-1a-build-order)
  - [Phase 1B: The Useful Workflow, in Three Internal Exits](#phase-1b-the-useful-workflow-in-three-internal-exits)
    - [1B.0: The Useful Loop](#1b0-the-useful-loop)
    - [1B.1: Decision, Operational, and Provider Closure](#1b1-decision-operational-and-provider-closure)
    - [1B.2: The Initiative View](#1b2-the-initiative-view)
  - [One Daemon for Every Project, in Three Stages](#one-daemon-for-every-project-in-three-stages)
  - [Timeline Strips, Work Status, and Cause Counts](#timeline-strips-work-status-and-cause-counts)
  - [External-Harness Submission](#external-harness-submission)
  - [Implementation Coordination (Building Freeside with Agents)](#implementation-coordination-building-freeside-with-agents)
  - [Phase 2: Breadth and Hardening](#phase-2-breadth-and-hardening)
  - [Phase 3: Comprehension and Interaction](#phase-3-comprehension-and-interaction)
  - [Phase 4: Generalization](#phase-4-generalization)
- [12. Exit Criteria Definitions](#12-exit-criteria-definitions)
- [13. Decisions Log](#13-decisions-log)
- [14. Risks](#14-risks)
- [15. Naming and References](#15-naming-and-references)
  - [Product and Subsystem Names](#product-and-subsystem-names)
  - [Visual Identity](#visual-identity)
  - [Coordination Names](#coordination-names)
  - [Reference Shelf](#reference-shelf)

---

## 1. What Freeside Is

**Freeside is a local, durable workflow controller that grants agents the autonomy to turn tasks into evidence-backed pull requests and interrupts me only when judgment is required.**

**Freeside is an agentic development environment (ADE).** Harnesses such as
Claude Code and Codex run the agent's inner loop. Freeside runs the outer
loop. It controls:

- what work starts;
- where it runs and what capabilities it receives;
- which credentials and network paths are withheld;
- what evidence is required before the work counts as done;
- when a human must decide; and
- what state survives a crash.

The daemon is Freeside's control plane: the part that makes those decisions
and keeps that state, so the environment keeps working without you in it.

The brand register's tagline puts it plainly: *the harness runs the agent;
you hold the reins.*

The supported reference deployment is a Mac Studio. The daemon core remains
Linux-portable under Section [3.3](#33-portability).

### Vocabulary

A **task** is a requested piece of work tracked from intake through
specification, execution, review, and completion. Its identity persists
across specification revisions and retries. Three terms cover the work model,
and every document, command, screen, and contract uses them the same way:

- **Task:** the named undertaking, with its source, project, and lifecycle.
  The task carries the human-readable name the clients lead with; the project
  and the bound issue are its metadata, never its name.
- **Run:** an execution belonging to that task. A specification run and each
  implementation attempt are runs of one task. Remediation stays inside the
  run whose review loop drove it, as stage attempts under Section [7](#7-review-policy), never a
  run of its own. A campaign (Section [5.12](#512-workflow-definition-initiators-and-artifacts)) groups implementation attempts
  against one unchanged approved specification and links them to the
  specification run. A task can span several campaigns as its approved
  specification changes. A campaign is execution history, not a fourth
  concept the clients lead with; Section [10](#10-operations-and-onboarding)'s
  `freesided reattempt --campaign` selector is where an operator names one.
- **Attention item:** a decision or intervention needed from the operator,
  optionally associated with a task. A system-health or project-scoped item
  has no task.

The app's navigation lists tasks; a task's runs appear within it. The domain
and API name the entity `Task` and reference it by `task_id`.

### The End-to-End Workflow

1. A manual submission from the CLI or a paired client, a labeled issue, or
   a scanner proposal creates a task.
2. A specifier turns it into a specification. It is given no web tool: a
   researcher answers its research questions with a stored report, and the
   daemon fetches allowlisted sources (Section
   [5.4](#54-credential-modes-egress-profiles-and-concurrency)). When the
   submission is a sketch, the specifier asks me first.
3. I approve the specification in the attention inbox. For a task bound to an
   issue, the daemon posts the specifier's public plan as one comment on that
   issue as soon as the specification is produced, and approving marks that
   comment approved. The comment is also the issue's work claim.
4. An agent implements it in an isolated workspace with no GitHub credentials.
5. After the agent exits, a proven workspace handoff carries the result into
   the hostile import boundary, which runs out of process, and then into a
   fresh checkout.
6. A trusted recipe verifies the candidate and captures evidence, as cordoned
   checks on a host in cordoned mode or in a clean environment in ward mode.
7. Independent review, finding adjudication, and yield-driven remediation
   run within explicit emergency brakes.
8. The daemon publishes the verified, reviewed candidate under an audited
   GitHub trust profile.
9. A ready-for-final-review item appears on my phone with mechanical evidence.
10. I review and merge the pull request on GitHub.

The attention inbox is part of the control system, not a notification wrapper.
The daemon owns its lifecycle, staleness, synchronization, and concurrency
rules.

| Authority | Owns |
| --- | --- |
| GitHub | Source, issues, pull requests, reviews, checks, and merge |
| Freeside | Workflow execution, durable decisions, routing, and approvals |

Freeside is a personal-leverage tool. Useful, correct work must be worth more
than the attention, maintenance, money, and risk it costs. The manual workflow
already shows that specification, implementation, and iterative review are
useful. The open question is whether Freeside can make that workflow safe,
durable, and low-attention without moving the danger into provider credentials,
CI, artifact import, stale approvals, or interruption creep.

The project succeeds only if all four claims hold:

1. **Useful, correct work per unit of my attention rises** against a
   passively logged, normalized baseline.
2. **Decision quality is preserved.**
3. **Safety invariants hold** under Section [12](#12-exit-criteria-definitions), verified by conformance and
   adversarial tests, never read off telemetry.
4. **Autonomy is preserved:** exceptional interruptions remain rare and trend
   down under Section [3.2](#32-the-interruption-budget).

These claims are gates, not the goal. Even if all four hold, cost and
maintenance still decide whether Freeside creates a positive return.

## 2. Goals and Non-Goals

### Goals

1. **Treat attention routing as a first-class system.** Durable AttentionItems
   have lifecycles, type-specific actions, optimistic concurrency, cross-device
   synchronization, honest per-delivery status, push notification, and
   self-contained decision cards on iPhone and Mac.
2. **Keep specification in the tested value proposition, but severable.** Its
   research arrives as stored artifacts, a researcher's reports and
   daemon-fetched sources, never as web access for the specifier (Section
   [5.4](#54-credential-modes-egress-profiles-and-concurrency)). (Decider: user.)
3. **Support autonomous initiation.** Manual, label, and scan initiators run in
   `propose` or `auto_start` mode.
4. **Use yield-driven review remediation.** Round counts are emergency brakes,
   not the normal stopping rule, and the Section [7](#7-review-policy) drift audit judges the
   change as a whole, not only the stream of findings.
5. **Bound execution.** Capabilities are fixed at spawn; no workspace receives
   GitHub credentials; every run declares a credential mode; every stage uses a
   named egress profile with an honest risk class; post-agent handoff is proven;
   import is hostile and out of process; verification recipes are trusted.
6. **Contain CI privilege.** Agent-authored code never reaches secret-bearing or
   privileged CI and never changes automation-control paths through the ordinary
   workflow, unless the repository's trust profile marks those changes
   advisory; then a candidate's workflow may ask for whatever authority the
   repository's settings give a pull-request job (Section
   [5.5](#55-the-ci-trust-boundary)). A trust profile
   attests the authority a PR job actually holds.
7. **Operate remotely from iPhone.** The human judges at gates, then performs
   final review and merge on GitHub.
8. **Let chat author artifacts and the engine execute them.**
9. **Let verification define completion.** It is deterministic and
   recipe-trusted: clean-room in ward mode, and cordoned checks on a host in
   cordoned mode, where local verification is the agent's own work checked
   again on a host and the project's CI and the owner's review are the
   independent check (revisions 137 and 150). The verifier
   captures visual evidence; the implementer does not claim it. Provenance is machine-enforced (Section [5.15](#515-evidence-and-images)).
10. **Make decisions durable.** Committed decisions survive restart; external
    effects converge; database and artifact state restore coherently from
    complete encrypted checkpoints; clients converge on daemon state.
11. **Record enough instrumentation for agent-driven optimization** (Section [8](#8-observability-and-optimization-telemetry)).
12. **Make operational simplicity a 1A exit criterion.** Automate setup only
    after interfaces survive real use. Privileged installation is a narrow
    elevation boundary, and the daemon never retains root. (Decider: user.)

### Non-Goals

1. Freeside is not an IDE or code-review surface. Code review and merging stay
   on GitHub; Freeside owns workflow decisions and approvals. A human decision
   on each PR is the accountability checkpoint. Today that decision is the
   merge itself. Whether narrow, risk-bounded
   classes of change ever earn automatic merge is deliberately left open.
   The ready card's review guide (Section [9](#9-comprehension), Summary Provenance) orders a
   reading of the change and points into the PR. That is navigation, not
   review: no stop carries a verdict, a reply, or a resolution. The operator
   still reviews the change on GitHub, and it lands only on their decision.
2. It is not a product for hypothetical users: no multi-tenancy or billing.
3. It is **not a harness**. It uses sanctioned vendor batch interfaces and never
   owns a model loop.
4. It does not modify itself at runtime. Control-plane configuration is never
   hot-modified.
5. Silent provider fallback, voice, a pipeline DSL, and briefings are out of
   scope until recorded outcomes from later phases justify them. A project
   lineup may name a switch for an expiry or capacity failure, never a quota
   failure; that switch is explicit and recorded, so it is not fallback
   (Section [4](#4-the-attention-model)).
6. It is neither a formal pre-build validation study nor a generic CI security
   auditor.
7. It is not a general-purpose synchronization platform. Server-authoritative
   snapshots are enough; there is no client-facing event log and no CRDT.
8. It never requires a service that Freeside operates. Phase 1 depends on no
   such service, and the fully unmanaged deployment stays first-class
   permanently. Managed infrastructure may come later (Section [5.1](#51-overview)) to remove
   operational friction, but it is optional convenience, never control-plane
   authority. Losing it may cost convenience (reachability, delivery, or
   portable operation), never local state or standalone workflow authority.
   One scoped exception: in portable mode, replica storage carries head trust,
   meaning activation fencing and the recovery frontier (Section [5.1](#51-overview)).

## 3. Operating Principles

### 3.1 Autonomy Inside the Ward

Autonomy is the default. Gates exist only at trust-boundary crossings and the
two designed judgment points.

Repeated exceptional interruptions trigger a policy review. An eligible
repetition may produce a policy-change proposal. Promoting a proposal to a
standing grant requires low risk, stable preconditions, and bounded downside;
repetition alone is never enough. Safety invariants and
non-waivable gates never auto-promote and never offer a bypass.

The following classes are non-waivable:

- GitHub credential separation;
- CI trust-profile validity;
- candidate changes to automation-control paths where the trust profile
  blocks them, which is the default (a reviewer-instruction edit is
  advisory, Section [5.8](#58-control-plane-trust));
- control-plane modifications to paths the trust profile protects;
- stale-approval rejection;
- failed runner conformance of the run's own class, including that class's
  workspace-handoff gate; a cordoned run's denials are never waived, and a
  project's Simulator or desktop-control setting waives none: it lifts only
  its own part, on a host whose run account isn't the daemon owner's, and
  records the run as uncordoned (Section
  [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
  Runs);
- host reachability;
- artifact-integrity failure;
- secret detection; and
- capability escalation outside approved manifests.

Which repository-specific paths a trust profile protects, and whether it
marks automation-control advisory, the owner decides at profile review,
never per run (Section [5.5](#55-the-ci-trust-boundary)).

### 3.2 The Interruption Budget

Every AttentionItem is tagged `planned_gate` or `exceptional`. The exceptional
rate is a health metric; a rising rate is a defect, subject to Section [3.1](#31-autonomy-inside-the-ward).

**Self-service rule:** when an eligible class of interruption recurs, the user
must be able to resolve the whole class through the control-plane proposal
path.

**An effect is autonomous by default, and policy gates it per effect.** Where
a Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)
effect has an autonomous path and a human-decision path, the autonomous path
is the default. Per-project policy turns the human gate on for one effect at a
time, through that effect's own `gates.<effect>` key; no single switch gates
every effect. The rule covers the effects that have such a key: the
source-issue closure (`gates.source_issue_closure`), follow-up filing
(`gates.follow_up_filing`), and the `issue_comment` kind
(`gates.issue_comment`). A `task_proposal`'s start is not one of them: intake
mode and its proof rules (Sections
[5.11](#511-github-integration-reconciliation-plus-intake) and
[5.17](#517-follow-up-issue-filing)) govern it, and no absent key loosens
them. An absent or false key leaves the effect autonomous, and a value that
doesn't parse turns its gate on, so a typo never removes a person. An unmet
precondition of the autonomous path refuses autonomy: the effect takes the
human path, and a notice names the missing precondition, so the effect never
falls back to a card silently. Caps stay in force on either path. An attention
item that exists because a finding needs judgment (`review_dispute`,
`finding_adjudication`) is not a gate, and no `gates.<effect>` key removes it.
The workflow's stage gates (`gates.spec_approval`,
`gates.before_final_review`) share the namespace but gate stages, not effects,
so this rule leaves their values as the preset sets them. A precondition that
binds both paths is not an unmet precondition of autonomy: when it fails, the
effect is refused, not carded.

**Rein is a convenience preset, not a security dial.** When a run is created,
the preset expands into explicit resolved policy, stored with a digest and the
provenance of each key. An explicitly set key overrides the preset default, and
the override is visible. Keys resolve in two policy layers over the built-in
default: a project setting wins over a general setting, which every project
inherits, and a general setting wins over the default. The resolved policy
records the winning layer as each key's provenance. A key the Workflow
settings pane exposes resolves from those stored layers only; a key the pane
doesn't expose keeps resolving from the policy file a submission names. A
cap is a default each project inherits and may override, never a budget shared
across repositories. Not yet built: #3145 builds the layers and the pane.

Work on Freeside itself often touches control-plane paths. Freeside's trust
profile protects no repository-specific path and marks automation-control
advisory, so that work doesn't stop on those paths. The owner accepts that
a candidate editing a check script is graded by its own edit, and that the
plan's materiality gate rests on the owner's review of the pull request
(Section [11](#11-roadmap-build-order-and-coordination); Freeside's profile
takes `advisory` at its next onboarding review).

### 3.3 Portability

macOS is the supported reference deployment. The daemon core remains
Linux-portable and is built and tested on Linux from day one.

Linux becomes supported only when one named distribution, architecture, and
`linux_vm` backend pass the complete setup, conformance, execution, recovery,
and upgrade suite. Running provider credentials on a cloud host adds exposure;
that exposure must appear in the residual-risk documentation. (Decider: user.)

A Linux host would enter as an execution host (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution Hosts),
never as the control plane. Execution hosts run cordoned launches on macOS
today and wards stay on the daemon's host (revision 137), so a Linux host
waits for a later revision. `subscription_injected` (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency)) would be required
on any host the owner does not physically hold (revision 95). That mode is
held by owner decision (revision 103), so no such host is enrolled until a
revision lifts the hold.

### 3.4 Simplicity

Setup, onboarding, and upkeep are product features with committed targets
(Section [10](#10-operations-and-onboarding)). A permissive first run uses the honest `attended_dev` operating
mode (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)), never a bypass. Strict settings always gate `unattended`
operation.

### 3.5 Oversight

Oversight is part of my contribution, not pure overhead. It catches failures
early, so it can't be optional. Oversight also needs to be frictionless because
chores get skipped. Sections [8](#8-observability-and-optimization-telemetry) and [9](#9-comprehension) define the tools for that: honest attention
telemetry and sampled decision audits.

## 4. The Attention Model

### Core Records

**AttentionItem** contains:

`id`, `project_id`, immutable `created_at` (nullable only for legacy records),
`subject {subject_type: task | run | proposal_batch | project | system, subject_id,
run_id?, task_id?}`, `type`, `priority`, `reason`,
`requested_decision`, `recommendation?`, `evidence_snapshot`, `agent_claims`,
`artifact_digests`, `decision_surface {epoch, digest}` (the daemon-owned
identity defined under Recommendation sources below; #917 carries it through
sync), `pr_head_sha`, `pr_reference? {repo, number}`, `item_version`,
`interruption_class`, `conversation_id?`, derived timing aggregates,
`expires_when`, `review_recovery_binding?`,
`codex_reenrollment_recovery_binding?`, `review_configuration_recovery?`, and
`status`.

`evidence_snapshot` holds engine facts and artifacts, and only artifacts the
verifier or the daemon produced under an approved recipe (Section [5.15](#515-evidence-and-images)). Agent
claims are labeled as claims. Cards render image attachments straight from the
artifact store, addressed by digest.

**AttentionDelivery** records one delivery attempt:

`item_id`, `device_id`, `channel`, `attempt`, `submitted_at`,
`channel_accepted_at`, `opened_at`, and `delivery_status`.

A provider accepting a notification is never called “delivered.” Any stronger
word needs a real receipt from the device. The headline attention-latency
metric is the time from opening an item to deciding it; the Section [1](#1-what-freeside-is) measure,
useful, correct work per unit of attention, governs. An item's timing fields
are aggregates derived from its deliveries.

**TaskCancellation** records a task-scoped Stop independently of attention
items, display lifecycle, and WIP. An operator device can request it while a task
is queued or in specification, implementation, review, or verification; an
operator completion or delete (below) can request it in any phase that holds
the task's WIP. The
record is absent (explicit null in sync), `requested`, `failed_to_stop`, or
`confirmed`. Acceptance is not termination. Existing attention-item Stop
semantics remain unchanged until their runtime adapters adopt this contract.
A terminal-looking run, resolved card, abandonment, missing result, or timeout
never proves quiescence.

**Operator completion** (`complete_task`) lets an operator device mark a task
finished when its work ended outside Freeside or needed no tracked PR. It
records an `operator_completed` lifecycle fact. That fact is not a GitHub
completion and never stands in for one: no merged-PR or closed-issue record
is made, so what GitHub says about the work stays the only completion truth
that issue dependencies read. A task with no `started` lifecycle fact refuses
it.

**Soft-delete** (`delete_task`) lets an operator device remove a task from
view. It records durable deletion state on the task and removes no record:
runs, evidence, usage, audit ledgers, and every reference to the task stay
intact, so a later restore stays possible.

**Teardown before terminal.** Both commands are accepted on an active task.
On a task that holds WIP, either one first requests a `TaskCancellation`, in
any phase that holds it, final review and waits included, or joins the
task's cancellation already `requested` or `failed_to_stop`. Its outcome
commits only in the transaction that records the cancellation `confirmed`.
Until then the task shows `completing` or `deleting`, and is neither finished
nor hidden. On `failed_to_stop` the outcome stays pending and the existing
remedy applies: the cancellation's failed state stays visible, and the
administrative `freesided abandon` releases the task. Abandonment ends the
pending outcome without committing it, and a later confirmation of that
cancellation commits nothing; the abandoned task holds no WIP, so a new
command then gets its outcome at once. A task that holds no WIP, including one
already stopped, gets its outcome in the accepting transaction. While one
outcome is pending, the other command is refused. A deleted task refuses
both and is never re-admitted.

### Phase 1 Item Types and Actions

Approval is not a universal action.

| Item type | Available actions and behavior |
| --- | --- |
| `spec_approval` | Approve, request changes, discuss, or stop. Render the full specification. For a task bound to an issue, say that the daemon posts the public plan to that issue's specification comment without waiting for this decision, when the repository's trust profile allows it, and that approving marks the comment approved, and render the public plan or say that only the daemon's frame shows (Section [5.11](#511-github-integration-reconciliation-plus-intake)). A revision shows the diff from the last reviewed version, prior comments, and claimed addressals. |
| `review_diminishing_returns` | Finish now; apply the current batch and finish; continue under specified policy; or turn a recurring preference into a project-policy proposal PR. It never mutates policy directly. |
| `review_dispute` | For routed findings: choose a route for every listed finding and submit `adjudicate_findings`, discuss, or stop. Decline and defer are always offered; remediate requires a located finding within the run's declared paths. A routed dispute may list fewer findings than it binds; the rest already have stored adjudication routes, which do not imply completed remediation. The displayed finding IDs are stored independently and fixed when the card becomes routed. The complete decision over the listed findings records a human adjudication and resumes routing. For an observation-only shadow finding: approve continuation without routing the finding, discuss, or stop; only approve lets the run reach readiness, and stop ends the run and raises the normal durable publication-blocked surface. For a completed publication cycle whose trust recheck needs code changes: approve one remediation continuation on the existing owned PR, discuss, or stop. Without a published PR, approve records an acknowledgment-only refusal. |
| `finding_adjudication` | Accept the recommended route, choose an offered alternative, discuss, or stop (added with the Section [7](#7-review-policy) adjudication routing, 1B). Acceptance binds to the adjudication artifact digest and the item version; a Discuss response re-invokes adjudication against the same version bindings, and the new artifact supersedes the item. Stop leaves the run parked. |
| `review_contradiction` | Recover only the exact persisted contradiction named by the card, or leave it parked. The card renders the bound run, invocation, round, base SHA, head SHA, and immutable failure-body digest; recovery preserves the original failure evidence. |
| `review_configuration` | Adopt the review configuration (`adopt_review_configuration`), discuss, or stop. The run is parked, not terminal. Adopting authorizes one operator-approved profile supersession, limited to review configuration, for exactly the parked failure the card's binding names. The superseding profile is resolved at decision time as the repository's currently activated revision and re-gated on every read. Stop concludes the run as a configuration failure, as it always did. The card renders the same bound coordinates as `review_contradiction` plus the digest of the superseded profile. |
| `execution_failure` | Retry; retry with a predefined policy-allowed capability manifest; discuss; or stop. When the failure is classified as provider quota, credential expiry, or capacity, the card also offers retry under a qualified alternate selection, or wait (see the explicit alternate-agent retry below). When a container was killed at its memory limit, the card also offers a retry at the next larger size policy allows (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Machine Capacity). |
| `agent_question` | Answer and retry, answer without retry, or stop. |
| `publish_blocked` | Rerun trust evaluation, inspect the trust failure, or stop. When the held run's pull request already exists, the item carries its `pr_reference` and the card also offers viewing the PR (navigation, not resolution); a hold opened before publication gains the reference once and never changes it. Which publication path a repository uses is repository configuration, never a per-item choice (revision 44). |
| `ready_for_final_review` | Bound to the task. View the PR (navigation, not resolution), return work to the agent with feedback, `mark_seen`, dismiss, or stop. It stays active until Freeside observes merge or close, work is returned, the item is dismissed, or the task is completed or deleted (Core Records, above). Returning published work starts a new feedback invocation in the same run and supersedes this item; any later final-review item has a new publication identity and exact head binding. Evidence and approvals retain their exact run, artifact-digest, and PR-head bindings. |
| `task_proposal` | Start, **start with changes**, decline, or snooze. Start begins the task workflow from the exact accepted proposal artifact digest. “Start with changes” creates a revised proposal artifact, supersedes the original item, creates a new item version, and starts the task workflow from the exact revised digest. Either may carry operator-authored task lines, bound to the item version (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Admitted Agents; revision 73). It never uses unversioned ad hoc parameters. Proposals are grouped under `proposal_batch_id` with per-candidate decisions. |
| `effect_proposal` | Approve, **approve with changes**, decline, or snooze a proposed effect from the Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) registry (added in 1B with the registry; first instance: the source-issue closure proposal in 1B.1 (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)), which reaches this card only when project policy keeps the human gate on or as a fallback item (non-blocking under the default policy; a gate-on project still holds the PR until the closure question resolves), the policy actor otherwise recording the approval at publication; follow-up issue filings and comments on issues the task is not bound to (Section [5.17](#517-follow-up-issue-filing)) reuse the same card, and reach it only when the project's gate for that effect is on or an unmet precondition refuses autonomy (Section [3.2](#32-the-interruption-budget)); proposed watches follow once their schedule kind lands, Section [5.16](#516-the-durable-scheduler)). Approval binds to the proposal artifact digest; “approve with changes” creates a revised proposal artifact and supersedes the item, exactly as `task_proposal`'s start-with-changes. `task_proposal` remains its own type. |
| `system_health` | Acknowledge, run doctor, stop unattended operation, or, on the notice a stop raises, resume unattended operation; the rules follow the table. |

**`system_health` rules.** A revoked Codex identity marker also offers resolve
re-enrollment (`resolve_reenrollment`), but only once the marker carries the
immutable binding for its exact latest verified re-enrollment operation; the
command revalidates that operation and that marker occurrence inside the
transaction that resolves the item. Acknowledge means seen, never resolved; it
cannot clear a revoked identity.

Every item declares an immutable posture:

- `blocking` keeps the admission gate in place until the diagnostic clears,
  unattended operation is explicitly stopped, or a validated configuration
  supersedes it.
- `advisory` stays open and visible without blocking unrelated unattended
  admission. A type may clear it when its diagnostic ends, as an execution
  host's state does (Section
  [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution
  Hosts).

A stop is a durable operating transition: only an explicit resume reopens
unattended admission; a restart alone never does.

**Completion and delete close a task's items.** A committed operator
completion retires the task's open episode items, `ready_for_final_review`
included, and leaves its `effect_proposal` items as they are. A committed
delete supersedes every open item on the task, admitted `task_proposal` items
included. While either outcome is pending (Core Records, above), no item
changes.

Section [9](#9-comprehension) governs each type's presentation: what its card leads with and what
layers below.

**Explicit alternate-agent retry.** A credential expiry or capacity failure,
or a provider quota failure with no known reset (below), offers three
resolutions beyond discuss: retry under a
qualified alternate selection (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)), wait, or stop. Qualified is
failure-specific, read from recorded facts:

- A quota failure needs an enrollment on a different usage pool (two harness clients
  on one subscription share one, so that switch is an experiment, never a
  hedge).
- An expiry or revocation needs an enrollment with a valid generation.
- A capacity failure needs a different service route.

A quota failure parks the task instead of raising the card (revision 103).
The task keeps its line, and so its subscription, under a visible hold that
names the window's reset time, and at the reset, or sooner when a fresh
reading clears the exhausted mark, the role's next attempt is admitted on the
same line with no operator step. Nothing moves a task in flight to another
subscription automatically: the routing policy picks a subscription only for
a task's first admission (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), routing policy). Only the operator
moves a parked task, as a recorded handoff: with the alternate-agent retry
opened from the parked task, or with a task-line change. Either releases the
hold. The card's move re-pins the task: the router-sourced lines of every
role move to the chosen enrollment's pool, as the router would have written them
there, so a later role does not park again on the exhausted pool. A
triage-sourced line moves with them, and an escalated specifier moves to its
escalated counterpart on that pool, or to the standard selection there when
the pool has none, which the card states (revision 106). Operator lines stay as they are. The reset time comes from the
refusal or from a usage reading (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), usage observation). When
neither gives one, nothing can resume the task on its own, so the ordinary
card is raised with retry, wait, and stop. The park reads the pool's usage
record only for that reset and for the window's exhausted mark: it delays
the attempt on its line and never picks a selection, credential, or pool.

Wait leaves the task parked with the same card until the operator returns to it.
The offer is stated once here and applies on whichever card surfaces such a
failure, including a review-side quota or expiry failure; it never widens a
card's other actions.

Each explicit alternate-selection retry creates a new run of the same task. It preserves the
original failure and its evidence, re-evaluates cost owner and the Section [7](#7-review-policy) review-independence record
against the new selection, and continues provider state only where the adapter
proves compatibility (Section [5.8](#58-control-plane-trust); a different adapter is a fresh invocation).

By default the operator chooses from the card. A project lineup may instead name
the switch, an alternate enrollment, per failure class; it then happens and is carded, a recorded choice
like any other. That switch covers expiry and capacity failures only. A quota
failure parks the task as above, because a switch named for it would move a
task in flight automatically (revision 103). Freeside never learns a preferred selection from past switches, and
a switch is never silent (Section [2](#2-goals-and-non-goals) item 5; Section [14](#14-risks), single-provider
execution capacity). Switching the review selection opens a new convergence segment
(Section [7](#7-review-policy)): the new reviewer's first pass is not the old reviewer's next round.

**Recommendation authority.** An item may carry at most one
`recommendation {action, reason, source, provenance, confidence?}`. It selects
exactly one action from the item's own `requested_decision` and states a
reason; it never widens or reorders the offered set. `source` is part of the
contract because the card renders judgment differently from fact. The
required, immutable `provenance` is a closed union with one shape per source:
`daemon_policy {rule_digest, input_digest}` for deterministic policy computed
from canonical state; `agent_judgment {judgment_site, invocation_id,
artifact_digest}` for the schema-validated output of a declared Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)
judgment site; or `project_policy {policy_key, resolved_policy_digest,
application_digest}` for an explicit human or project policy choice.

Which source supplies the recommendation is derived entirely from current
authoritative state, never from the item or the caller. When it creates or
reconstructs an item, the daemon enumerates every eligible source record: every
record whose source-specific applicability gate matches the item's current
decision surface. Eligibility is counted per record: two applicable daemon
rules, two policy applications, or any other pair are two records, even when
they share a source class. Exactly one eligible record produces the canonical
recommendation. Zero or several eligible records produce no recommendation, and
the actions are offered with equal weight.

There is no precedence, source map, selector policy, ranking, or tie-break. The
stored optional recommendation must equal the exact derived output, including
when that output is absent. A mismatch invalidates only the recommendation,
which then doesn't render; the item and its decidable action set stay valid. An
eligibility change can therefore safely withdraw a recommendation that used to
lead.

Each authoritative source record commits to a daemon-owned decision-surface
identity for the item that contains it, not to `item_version`. The identity is
one persisted record per item:

`DecisionSurface {item_id, epoch, subject, requested_decision, pr_head_sha,
presented_artifact_digests, digest}`

`digest` is the value a source record commits to: the content address of the
canonical `{item_id, epoch, subject, requested_decision (sorted set),
pr_head_sha}`. It already names the item and the epoch, and Section [5.14](#514-client-synchronization-and-conversations)'s
`item_decision_surface_digest` is this digest. `presented_artifact_digests` is
transition state only and never enters the preimage. The record lives beside
the item, not on it; #917 projects `decision_surface {epoch, digest}` onto the
synchronized item. The mechanism satisfies four invariants:

- **Eligibility-independent:** Adding or removing an applicable source never
  advances the identity. Neither does a change in which record is the unique
  eligible one under the unique-or-none rule. The reason: a source record is
  never a member of the presented set, so admitting or removing one opens no
  epoch. A record that was once authoritative therefore never becomes
  permanently stranded.
- **Telemetry-stable:** Delivery, open, timing, status, `decided_at`,
  `expires_when`, readiness, the commit-plan notice, the PR
  reference, recovery bindings, and the recommendation field never advance the
  identity. General `item_version`, row `entity_version`, head, and
  full-artifact approval and command gates are unrelated to it.
- **Surface-distinguishing:** A change to `subject`, `requested_decision`,
  `pr_head_sha`, or the presented artifact set advances the epoch by exactly
  one and yields a new digest. Two presented sets on one item are always
  distinct epochs and two items are always distinct ids, so two genuinely
  different presented surfaces never share an identity. A reorder of
  `requested_decision` is not a change, and a field returning to a prior value
  is a new epoch, never a reuse.
- **Non-cyclic:** The preimage holds no artifact digest. So no source artifact
  ever commits to a digest set that contains its own final `artifact_digest`,
  and the identity of a coming epoch can be computed before the artifact that
  opens it is finalized. The producer computes the next surface for the
  prospective item, writes the surface's digest into the artifact, finalizes
  the artifact, and the item write that admits it derives the same value.

The epoch starts at 1 when the item is created. Only the store's single item
writer advances it, and it advances exactly when the item's structural fields or
its presented artifact set differ from the stored record.

An artifact is presented if and only if one of the item's presentation slots
references it: `evidence_snapshot`, `agent_claims`, or a type-specific binding
such as `finding_adjudication.adjudication_digest`. An artifact referenced only
by a recommendation's provenance slot is source-only and tied to eligibility: it
never enters the presented set. An artifact referenced by both a presentation
slot and a provenance slot is presented, so superseding it is a real surface
change (this is the finding-adjudicator case).

`daemon_policy` rule and input digests and `project_policy` application records
are not artifacts; they are never members of `artifact_digests` or of the
presented set, so the policy axis cannot strand a record. Readiness, base
freshness, yield history, and other rendered facts are not surface members
either; a source that depends on them binds them through its own input digest,
never through the identity.

The persisted daemon identity is the authority. A decoded or caller-supplied
value grants none. If the record is missing, or if its digest, structural
fields, or presented set disagree with the item, item reconstruction fails the
whole item closed. Checking a source record's committed digest against the
current record comes after that and is narrower: a mismatch there fails only
the recommendation closed.

The rule digest is the content address of the rule's semantics and is never
reused. Each authoritative source record must itself commit to the
decision-surface identity, so a valid source output can't be replayed onto a
foreign or newer decision surface.

Each source kind carries the identity its own way:

- It is part of `daemon_policy`'s canonical input.
- The finalized immutable `agent_judgment` artifact carries it, and the
  immutable invocation-to-artifact binding proves the source is authentic.
- `project_policy`'s daemon-authored, digest-addressed application record binds
  it alongside the policy key and the resolved policy digest.

`daemon_policy` and `project_policy` source records are not themselves bound
artifacts. Inputs prepared before an invocation cannot carry a decision surface
whose requested actions derive from that invocation's output, and a
caller-supplied item digest is never authority.

For the uniquely eligible record, the daemon resolves and authenticates the
provenance, recomputes the item's full canonical artifact-digest set, requires
any provenance `artifact_digest` to appear in that full set, and requires the
source record's committed digest to equal the current decision-surface digest.
It then rederives the canonical `action`, `reason`, and optional `confidence`
from the authenticated source-and-item pair.

Full `AttentionItem.artifact_digests` equality, and every approval or command
binding, still use the complete set, including the source artifact. Equality of
the item-side binding set therefore proves containment. The artifact-side
commitment is the decision-surface digest, which names the item and the epoch
its presented set belongs to without hashing any artifact, so it never needs the
artifact's own final content hash. A foreign item binding, a source mismatch, or
a payload difference rejects the recommendation; an invalid binding never
renders.

An `agent_judgment` recommendation is a labeled proposal. The type case is the
finding adjudicator's card for accepted parking routes: the item-level
recommendation endorses the accept-the-recommended-route action, while each finding's route, rationale,
producer, and confidence stay in the Section [7](#7-review-policy) adjudication artifact and are
never collapsed into this one field. `confidence` appears only when the
producer supplies it. An item without a recommendation offers equally weighted
choices. A client never infers a recommendation, and the order of
`requested_decision` carries no endorsement. Section [9](#9-comprehension) governs the
recommendation-led presentation.

### Lifecycle Rules

- Approvals bind to artifact digests and the PR head SHA. Changed inputs
  invalidate them.
- Retries supersede failures.
- Explicit abandonment closes one admitted workflow episode. Its open
  approvals, questions, recovery and review decisions, publication decisions,
  and run/task notices expire without `decided_at`; proposal ownership comes
  from the stored target binding. Independent system/project health and
  proposals remain unchanged. Previously terminal cards retain their history.
  Closure fences new work and effects for the episode's exact runs permanently,
  including after a new episode starts. It does not certify execution stopped.
- Resolutions are transactional and version-checked.
- A stale submission receives a conflict and the replacement item.
- Notifications are read-only hints, never authority.
- A fault class is suggested; one tap corrects it, and it may stay unknown.
- WIP caps count tasks, not runs, so retries do not inflate the cap. Initiative
  caps remain separate, and `max_parallel_executions` still counts executions.
  Membership starts at the task's latest admitted workflow start, including
  any authorized restart after completion or abandonment. Admission checks
  the cap at each such start. Count the task once until completion under its
  current work-unit binding (Section [5.18](#518-the-world-model-post-merge-recompute-and-frontier-projection)), bound confirmed task cancellation, or explicit operator abandonment
  is recorded after that start in recorded order. Earlier completion and
  abandonment facts remain history; they cannot release the new start's slot.
  Specification, implementation, waits, retryable failures, and final review
  all retain the slot. A retry or return-to-agent keeps it; a terminal run,
  card dismissal, or stopping an attempt does not release it. Unstarted or
  snoozed proposals do not count, even if intake reserved a run identity.
  This projection uses recorded task start, completion, and abandonment
  facts and confirmed cancellation, not just the newest run's lifecycle.
  Cancellation confirmation and any needed abandonment of its bound episode
  commit together. Pending or failed cancellation retains the slot. A task
  with no start releases none; a completed episode keeps its completion.
  The all-work view is Freeside's
  deterministic initiative projection (Sections [5.18](#518-the-world-model-post-merge-recompute-and-frontier-projection) and [11](#11-roadmap-build-order-and-coordination)); GitHub Projects
  no longer serves that role (overturned, revision 25).

## 5. Architecture

### 5.1 Overview

```
GitHub  <── reconciliation and publication ──>  freesided
                                                    │
                               execution, import, verification, storage
                                                    │
                          Freeside app  <── sync ────┘
```

| Component | Responsibility |
| --- | --- |
| **GitHub** | Owns source, issues, PRs, reviews, checks, and merge. Native Codex review, when observed, is recorded as best-effort extra evidence (Section [7](#7-review-policy)). Freeside reconciles each active resource independently; there is no global cursor. |
| **Event inbox** | Accepts reconciled GitHub state, intake scans, cron events, and manual events idempotently. |
| **Workflow engine** | Runs code-defined state machines using policy from configuration. It records the resolved rein-policy digest for each run. The daemon computes each run's separate active and elapsed clocks from the run's recorded history and serves them with the intervals behind them, each hold with its reason, so a client does no clock arithmetic (revision 126, tracker #3231). |
| **Scheduler** | Owns the closed union of durable schedule kinds, fire-time validation, and transactional redelivery (Section [5.16](#516-the-durable-scheduler)). |
| **signet** | Owns AttentionItems, deliveries, conversations, synchronization, device pairing, and ntfy integration. |
| **Research fetcher** | Retrieves immutable, digest-addressed research artifacts for agents. |
| **StageDriver** | Runs bounded local agent batch jobs: Claude in Phase 1; Codex joins in Phase 2 (Section [11](#11-roadmap-build-order-and-coordination); revision 99). A permanent fake supports deterministic tests. |
| **ReviewSource** | Runs the Freeside-invoked review stage; the first production binding is a local Codex invocation (Section [7](#7-review-policy)). A permanent fake supports deterministic tests. |
| **Finding classifier** | Adds versioned annotations to immutable raw review findings. |
| **ward** | Provides runner capability classes, workspace-handoff capabilities, per-stage egress, operating modes, and conformance checks. |
| **gauntlet** | Runs out of process. It normalizes export, treats import and evidence as hostile, builds a fresh checkout, and starts verification (cordoned checks on a host in cordoned mode, or clean verification in ward mode) and evidence capture. |
| **Git/publish** | Owns all GitHub credentials, deterministic external identities, invocation reconciliation, and, in 1B, the EvidencePublisher. |
| **Store** | Uses SQLite with inbox/outbox and a content-addressed artifact store. Section [5.10](#510-coherent-backup-encrypted-checkpoints) defines encrypted checkpointed backup. |
| **Sync API** | Serves atomic snapshots with revision, epoch, and invalidation semantics. |
| **Freeside app** | Provides the SwiftUI macOS and iOS inbox, decision detail, task list, and task timeline with each run's timeline beneath it, using platform-protected caches. |

**Core authority and replaceable infrastructure.** The daemon and clients own
application semantics and authentication. Remote reachability (Section [5.2](#52-the-daemon-and-its-supervisor)),
notification delivery, replica storage (Section [5.10](#510-coherent-backup-encrypted-checkpoints)), and external health
monitoring are replaceable infrastructure boundaries. Each has a reference
implementation the operator selects, and each may later get a Freeside-operated
managed implementation. The Section [5.10](#510-coherent-backup-encrypted-checkpoints) replica-store contract is the template:
a capability-based requirement set with a named first reference backend that is
never an architectural assumption. One rule governs every such boundary: managed
infrastructure may improve reachability, availability, storage, and delivery,
but it never becomes necessary for workflow authority or local operation, and it
never increases Freeside's authority.

One scoped exception is stated outright rather than implied away. In portable
mode the Section [5.10](#510-coherent-backup-encrypted-checkpoints) replica store is by design the oracle for both activation
fencing and the recovery frontier. So every replica backend, operator-selected
or Freeside-managed, sits inside the authority trust boundary for host
activation and for how current the restored frontier is. The unconditional rule
covers reachability, notification delivery, and monitoring; a managed replica
backend is admissible only under the Section [5.10](#510-coherent-backup-encrypted-checkpoints) contract, with that fencing
trust acknowledged.

Notification delivery follows the same pattern. ntfy (hosted or self-hosted) is
the Phase 1 reference channel, and a Freeside-operated push service is a
possible later channel. Section [4](#4-the-attention-model)'s AttentionDelivery semantics stay
channel-neutral: no channel implementation type enters the contract, a provider
accepting a notification stays distinct from delivery evidence, and
notifications remain non-authoritative hints.

This boundary is deliberately narrow. The authoritative components (SQLite
workflow state, conversations, AttentionItems, scheduling, approvals, agent
execution, verification, GitHub and provider credentials, artifact authority)
get no cloud seam.

### 5.2 The Daemon and Its Supervisor

`freesided` is a single static Go binary. A supervisor keeps it running. The
daemon never supervises itself, and launchd/systemd knowledge never enters
`daemon/`: unit files and their registration live with the install tooling
and the operator app.

**Supervision modes** (decider: user; revision 27):

- **Mac-first single-operator (Phase 1):** a per-user launchd LaunchAgent in
  the operator's login session, registered by the Freeside Mac app through
  `SMAppService` from a plist shipped in the app bundle, with `KeepAlive`.
  The app installs and triggers; launchd supervises. This path has no
  privileged step: the daemon drives Apple `container` and per-user
  tooling, and the operator account is the isolation boundary (state and
  credentials stay `0700`/`0600` under it, so other accounts cannot access
  them). The accepted Phase 1 cost: the daemon lives in the login session,
  so unattended operation assumes a logged-in operator. The
  terminal-launched process this replaces had the same bound.
- **Hardened (multi-user or server hosts, deferred):** a dedicated-user
  LaunchDaemon or systemd unit installed through the Section [10](#10-operations-and-onboarding) elevation
  helper. It gives boot-time start, logout survival, and operator isolation.
  It stays the end state but is not scheduled in Phase 1.

`prod` and `dev` are the supervised environment tiers and `ephemeral` is the
bare foreground run (Section [10](#10-operations-and-onboarding), Environments).

**The daemon never runs as root.** One-time privileged work, such as creating
the user and installing the LaunchDaemon on the hardened path, lives in a
narrow elevation helper. Privileged services bind only to loopback or
Tailscale.

**Exit discipline.** Every deliberate stop is durable and happens in-process;
the process exits only involuntarily or to be restarted. Today's fatal-channel
writers and exit paths fall into these classes:

- **Durable stop** (close unattended admission durably through the Section [4](#4-the-attention-model)
  gate: an operator stop appends the stop transition, and a system stop files a
  blocking `system_health` item; keep serving reads; only an explicit resume
  reopens admission, and a restart never does):
  - store I/O and correctness failures in any long-running loop (the workflow
    reconcile loop, a scheduler pass, active-resource enumeration or commit). An
    invariant on durable state recurs on restart, and a respawn loop would hide
    it;
  - local backup maintenance failure, meaning persistent disk or encryption
    damage (Section [5.10](#510-coherent-backup-encrypted-checkpoints));
  - a doctor or janitor pass failure with a local or definitively classified
    cause (an unreadable operational source, revoked or broken GitHub App
    authority). Health can no longer be asserted. This settles the doctor
    source-error posture, which the operational-command packaging decision had
    deferred;
  - an externally caused pass or lane failure once it persists (the
    implementation unit sets the consecutive-failure threshold). A transient
    external failure alone never stops or exits: it retries on its cadence or
    backoff and is recorded.
- **Restart-safe exit:** a post-bind HTTP serve fault. Without the API surface
  the daemon cannot serve even read-only state, and a fresh bind plausibly
  clears the fault.
- **Process exit (involuntary):** panics and invariant violations, and startup
  failures from flag validation through migrations and the initial doctor pass.
  A startup failure before the store opens cannot record a durable stop, by
  construction. The supervisor restarts these under its throttle. Crash-looping
  shows as `started_at` churn on `/health` and, from 1B.1, as the external
  probe's alarm.

After this contract the daemon's fatal channel carries only the two exit
classes; every durable-stop condition is consumed before it reaches the channel.

**Restart policy.** Restart always, under the platform throttle. This is safe
only because every deliberate stop is in-process and durable: a restart can
resume only work the contract says is safe to resume, and Section [4](#4-the-attention-model)'s rule
stands for the operator stop and for every system stop (a restart never
reopens unattended admission). The update drain below is the one state a
start may lift, and among starts only that of a different build lifts it.

**Execution pause** (revision 125; Stage 1 of tracker #3201).
An execution pause is a use of the durable operator stop above, so a deputy
run (Section [10](#10-operations-and-onboarding), Environments) can hold the
App authority. `freesided execution pause` applies the stop, lets running
work finish, releases the authority, and exits to be restarted: a deliberate
exit on the operator's command, or a delegated proof session's (Section
[10](#10-operations-and-onboarding), Environments; revision 139), which this
contract allows, not a fault. The daemon comes back serving without a driver
and stays so across restarts until `freesided execution resume` lifts the
pause and the stop and restarts it again. The pause is not the update drain
below, which stays reserved for swapping builds, so a new build's start never
lifts a pause.

**Update drain** (revision 116;
[decision note](../devlog/2026-11-11-1630-graceful-updates-and-version-skew.md);
not built yet, tracker #3113). An update drains the daemon before it replaces
the build: the daemon keeps accepting submissions, starts no new launch, and
lets running launches finish. A drain is not the durable operator stop. It
exists only so an update can swap builds, so the new build's start ends it:
the drain lifts by itself when a different build starts, before that start's
first launch and before any publication. A restart of the same build
keeps the drain, so a crash in the middle of a drain can't resume launches in
the middle of a swap. An update that is abandoned or undone (Section
[10](#10-operations-and-onboarding), Environments) ends its own drain. Lifting
a drain never lifts an operator stop or a system stop.

**Forced update** (revision 116; not built yet, tracker #3113). The operator
may cancel the running launches instead of waiting for them. A canceled launch
re-runs under the next paragraph.

**Re-run after a restart** (revision 116; not built yet, tracker #3113). An
invocation the daemon loses to its own restart or cancels for a forced update
is attempted again without the operator, within the limit and in the order
Section [5.9](#59-durability-effectively-once) sets. Repeated restarts hold
every launch and raise one item, so a daemon that keeps crashing doesn't spend
each invocation's limit and raise a card for each. That hold is a system stop,
so no restart lifts it. A launch lost on an extra
host keeps its own rule (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution
Hosts). The implementing units set the limit and what counts as repeated.

**Stop.** Supervisor stop is SIGTERM with an effectively unlimited exit timeout,
because credential-lease teardown is unbounded by design (decider: user; the
stop-wait fork is decided on the unlimited side, because any finite grace period
recreates SIGKILL mid-lease, and a bounded credential-safe teardown is deferred
hardening, not a tunable). SIGKILL and power loss remain crash-equivalent;
kill-recovery covers them.

**Reachability.** Signet's authenticated HTTP and WebSocket API is one
application protocol, exposed unchanged over every reachability mode: direct
loopback, Tailscale, and a possible future managed relay (Section [5.19](#519-deferred-subsystems-provisional-contracts)).
Tailscale is the Phase 1 reference remote-reachability mechanism, not an
architectural property of Signet; neither Tailscale nor its address model is
an architectural assumption. The Phase 1 security gate is unchanged: the
production API binds only to loopback or an exact verified Tailscale-owned
address. A daemon bound to a Tailscale-owned address also serves the same API
on loopback at the same port, and same-host clients (the Mac app on the
daemon's own machine) always use loopback.
The reason is that a host VPN can drop a machine's traffic to its own Tailscale
address (reproduced with Mullvad), stranding a same-host client while other
tailnet devices still reach the daemon; loopback is the one same-host path no
host VPN can filter. This does not widen the gate: the gate's address set is
still loopback or one exact verified Tailscale-owned address, and a
both-listener daemon still reports `connection_mode: tailscale`. Reachability
restricts who can contact Signet; it never
authenticates anyone to it, because every mode presents the same Freeside
device credential (Section [5.14](#514-client-synchronization-and-conversations)). The seam stays architectural prose: no
reachability abstraction enters the daemon until a second real
implementation exists.

**Liveness and address.**

- Unauthenticated `GET /health` returns `{status, contract_digest,
  compatibility_level, compatibility_floor, version, started_at,
  features}`: liveness, the API contract's identity for diagnosis
  (`contract_digest`, the SHA-256 of `api/openapi.yaml`), the compatibility
  level and floor a client reads to decide whether it can talk to this
  daemon at all, the build version, crash-loop evidence (a moving start
  time under a supervisor), and the names of the features the build serves,
  which a client reads to turn off what an older daemon lacks (Section
  [5.14](#514-client-synchronization-and-conversations), Version skew;
  revision 117). The feature names describe the build, as the version does,
  and reveal no state. Everything richer stays on the authenticated
  surfaces (Sections [4](#4-the-attention-model) and [5.14](#514-client-synchronization-and-conversations)); the route tells an unpaired
  caller nothing more.
- Under supervision, the unit file sets an explicit fixed listen port per
  tier, never the ephemeral default (Section [10](#10-operations-and-onboarding), Environments), on loopback or
  on the exact verified Tailscale-owned address with its loopback twin
  (Reachability above). Bare foreground runs keep `127.0.0.1:0`.
- The daemon durably publishes readiness
  (`{api_url, pairing_code, environment, run_id, expires_at}`, the same
  fields as its one-shot stdout line) to a `0600` runtime file in the state
  directory on every start. `environment` stamps the daemon's tier (Section [10](#10-operations-and-onboarding),
  Environments), `run_id` is new on every start, and `expires_at` is the
  startup code's expiry, so a client never offers a code it knows is dead. Under a supervisor there
  is no terminal to read stdout, and same-user file readability is the same
  trust boundary as today's terminal. The stdout line remains for foreground
  runs. The app refuses a readiness file stamped for another environment, or
  an unstamped file with exactly the pre-stamp `{api_url, pairing_code}`
  fields (a daemon too old to write the stamp), and stops at its connect
  screen instead of falling back to another address.
- An operator running as the daemon's OS user can request a fresh code with
  `freesided pairing-code -state-dir <existing-state-directory>`. A private
  Unix socket authenticates kernel peer credentials on macOS and Linux and
  calls the running daemon's existing mint service. Its private advertisement
  is separate from startup readiness; a conflicting owner is refused and
  shutdown removes only owned control resources. The command prints the
  endpoint, code and expiry, without restarting or changing the workflow.
  The same socket carries operational commands that serve the running daemon;
  there is no network mint route or new paired-device authority.
- The away-from-host liveness probe stays outside the process (Section [5.16](#516-the-durable-scheduler)
  keeps process heartbeats as plain tickers). An external probe polls
  `/health` and notifies over ntfy when the daemon is unreachable or
  crash-looping; it lands in 1B.1. The local surface is the Mac app's menu
  bar presence (Section [10](#10-operations-and-onboarding)). The probe is replaceable monitoring
  infrastructure (Section [5.1](#51-overview)): the Phase 1 reference is
  operator-controlled. A future managed monitor may observe relay-connector
  presence, but it reports only what it can prove: connector presence is
  not daemon health, and managed-service uncertainty is never reported as
  host failure. Monitoring stays observational and never becomes workflow
  authority.

Storage and CI invariants:

- SQLite runs with WAL, `synchronous=FULL`, `foreign_keys=ON`, and a configured
  `busy_timeout`.
- CI builds and tests on macOS and Linux; macOS jobs stay lean.

### 5.3 Execution: StageDriver and ReviewSource

Every stage is a bounded batch job. The daemon assigns an `invocation_id` to
every external start, then reconciles every later operation by that ID:

- execution: start, inspect, stream, cancel, collect;
- review: `request_review`, inspect, poll, verify.

**Execution guarantee:** one committed invocation intent produces at most one
accepted result. The workflow never advances twice. Steering a running writer
(Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Writer
Outcome Authority; revision 137) sends it the operator's message mid-turn;
the stage stays one bounded job with one outcome.

Phase 1 uses:

- one harness adapter, **Claude Code**, in Phase 1. A second, the **Codex
  CLI**, was to join in 1B as an execution capacity hedge; revision 99 moved
  it to Phase 2 (Section [11](#11-roadmap-build-order-and-coordination)), and its pre-adoption gates (#401,
  closed 2026-08-02) still stand. Further adapters (pi first) follow as
  consumers of the same admitted-agent contract (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency));
- one production review source per deployment, a **Freeside-invoked local
  review** whose harness the reviewer lineup line selects: the Codex review
  binding, or since #397 a Claude review on the Claude adapter
  (Section [7](#7-review-policy); revision 92 authorized the promotion).
  GitHub-native Codex review is best-effort extra evidence and never
  satisfies the review requirement; and
- permanent fakes of both interfaces.

Google Antigravity's CLI joins Claude Code and the Codex CLI as a third
harness (revision 146): a review harness first, as ad hoc work on tracker
#3937, and a writer in Phase 2. Freeside reaches it only through its
supported interfaces: a launch that ends in a structured answer uses headless
`-p`, and an open-ended writer run uses ACP (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
Sign-In the CLI Holds).

The 1B shadow arm runs a fresh-context Claude review against the same head.
Freeside records its findings but never routes them. It was planned as the
dry run for promoting a selectable Claude ReviewSource (#397); revision 92
promotes it by owner decision instead (Section [7](#7-review-policy)).

**Freeside invokes review directly** (decider: user; revision 25, replacing "one
primary review source, CodexGitHubReview" and the former control-plane-triggered
review step). The 2026-07-31 live-run falsification (#427) showed that
GitHub-native Codex review has no trigger path visible to the App.

- Automatic review never starts for App-authored PRs.
- An App-authored `@codex review` request fails at account resolution.
- Reviews are head-bound, so every remediation push needs another valid trigger.
- A human-PAT trigger ties unattended operation to one person's account linkage,
  token lifecycle, quota, and attribution; that trigger was rejected as a
  production dependency.

Each review pass is therefore a control-plane invocation reconciled by
`invocation_id` like any other stage. Invocation failure closes safely under
Section [7](#7-review-policy)'s classification. Nested `AGENTS.md` guidance is documented Codex
behavior. Automatic re-review of remediation heads is a standing 1B integration
test. The Claude setup token's inference-only scope is contract-tested against
the pinned CLI.

**Session durability contract:** transcripts and artifacts are durable.
Workflow recovery is guaranteed from stage inputs, workspace state, and
artifacts; provider session resume is best effort. Capabilities are fixed at
spawn. If they are not enough, the stage emits a typed request and exits.

### 5.4 Credential Modes, Egress Profiles, and Concurrency

**No GitHub write credential ever enters any workspace.**

Every run declares and records one credential mode:

| Mode | Meaning |
| --- | --- |
| `subscription_contained` | Phase 1 default. The native vendor CLI holds the identity's own token for every stage role, in a ward's agent VM in ward mode or cordoned on a host in cordoned mode (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned Runs). The mode says who holds the token; the run's isolation class says what holds the agent. An Antigravity enrollment's CLI also signs in and renews by itself, and the daemon never touches its credential (Antigravity: A Sign-In the CLI Holds). In a ward the credential mount is read-only where permitted. The remaining exposure is an accepted, documented residual risk. |
| `subscription_injected` | Held by owner decision (revision 103); nothing schedules it until a revision lifts the hold. The design: the native vendor CLI runs unmodified with a per-run placeholder in the token's place. The run's proxy on the daemon host terminates provider TLS under a per-run CA and substitutes the identity's token on the declared provider authorities and paths only. The writer holds no provider secret. |
| `api_key_isolated` | Held with `subscription_injected` (revision 103), because it reuses that path with an API key in the token's place. |
| `local_trusted` | Permitted only for explicitly trusted inputs. |

**Credential delivery under `subscription_contained` (Claude).** The setup token
lives as a single read-only file on a per-identity credential volume. A
daemon-owned enrollment transaction authors or replaces that volume while no
execution can use the identity. Phase 1A mounts no per-identity writable Claude
state. The configuration, continuity, and scratch state ward supplies instead
([§5.8](#58-control-plane-trust)) is not credential state, and none of it is
reusable by a different invocation. The writer's spec environment carries no
credential, and the token value never appears in argv text, inspect reports,
ward journals, or driver state; the credential mount path and the launcher text are
the only durable traces. Mechanism: the daemon-supplied launcher reads the
token at exec
([`daemon/internal/exec/claude/spec.go`](../daemon/internal/exec/claude/spec.go)).
An Antigravity sign-in is never delivered this way: its CLI writes and renews
it on a Freeside-owned home that runs mount read-only (Antigravity: A Sign-In the CLI Holds).

In a ward, the credential stays ambient in the writer process tree (children
inherit it, and the mounted file is readable at agent privilege). That is the
documented residual this mode accepts in a ward, backstopped there by
`provider_only` egress and export secret scanning.

**A cordoned run under `subscription_contained`** (revisions 134 and 150,
#3469, #3472). Every cordoned role (specifier, researcher, implementer,
remediator, reviewer, and shadow reviewer) follows the same rules. The daemon
hands the enrolled identity's token, never the owner's own login, to the CLI
alone. The token never appears in argv, in any process's environment, or in
records and journals, and the CLI keeps its configuration in a per-invocation
directory Freeside owns for the run, never the owner's. The CLI keeps the
token out of its tools' environment, a pinned-CLI behavior re-proved with the
others below, and the cordon denies the run the credential volumes, so a tool
the agent runs doesn't hold it. On an extra host the token travels with each
launch and reaches the run's supervisor on an inherited pipe, and no extra
host stores it (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution Hosts;
revision 137). Residual: the CLI process holds the token in memory, and a
secret any other process on the account keeps in its environment is readable
from the run, because no rule hides it (Section [14](#14-risks)). The run is
backed by the cordon's denials and export secret scanning, and by the network
rule if it lands (#3477), not by `provider_only`. The hold on
`subscription_injected` stays: a cordoned run holds no placeholder.

**How each harness's credential reaches a launch on an extra host** (revision
155; not built yet). A role runs on any eligible host under any harness
admitted for it (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution Hosts,
Placement), so the rule is stated per harness. The paragraph above is
Claude's, and its rule binds every harness: the credential reaches the CLI
alone.

- **Claude.** The setup token travels with each launch on an inherited pipe,
  as above, and no host stores it.
- **Codex.** The launch's access-only credential file, the snapshot with no
  refresh token that a warded Codex review runs from today, travels with the
  launch as a Claude token does and is removed when its run ends. The daemon
  keeps the enrollment's store and refreshes it on its own
  host under the identity lease, so no host holds a Codex store or a refresh
  token. Unmeasured until #4394 reports: whether the CLI completes a turn
  from that file under the cordon, how long the file stays valid, whether a
  command the run starts can read it, and which rule would deny that without
  denying the CLI. If the spike finds no such rule, the question returns to
  the owner before a Codex launch runs cordoned on an extra host. A cordoned
  Codex
  launch also still needs its conformance record (Admission, step 3).
- **Antigravity.** No credential travels, because the daemon never handles
  this one. The owner signs in at each host's console, and that sign-in is
  the one provider credential an extra host stores. It is held: Antigravity
  runs only in a ward on the daemon's host until #4394 reports and a cordoned
  launch passes conformance (Antigravity: A Sign-In the CLI Holds).

A call launch's one credential reaches an extra host as its harness's launch
credential does (Roles and Launch Shapes).

The vendor behaviors this path depends on are pinned-CLI
empirical contracts, re-proved on every CLI version bump, not vendor-documented
guarantees; the work unit's decision note lists them. Where a harness's web
search runs, on the provider's servers or inside the ward, is one of them
(research for the specifier, below).

**Credential delivery under `subscription_injected`.** This paragraph
describes held design (revision 103): nothing runs it until a revision lifts
the hold. The writer receives a
per-run placeholder minted at handoff in the shape and place the vendor CLI
expects (the launcher's environment variable; for Codex, an `auth.json`
snapshot whose access token is well formed, carries the identity's claims,
and bears a void signature, because the CLI parses the claims locally), and a
per-run CA it trusts through each CLI's additive trust
variable, never one that replaces the system roots. The run's proxy, the same
daemon-host proxy that enforces `supports_enforced_provider_egress`,
terminates TLS for the declared provider authorities under that CA, verifies
the provider's own certificate against the system roots with the server name
pinned, and forwards a request only when it carries
exactly this run's placeholder as its bearer and names a path the profile
declares for the identity: inference and the CLI's metadata paths, never
token refresh, rotation, or account endpoints. On a forwarded request it
substitutes the identity's token for the placeholder, pins any account header
the CLI sends to the identity, and refuses a request that carries credential
shape anywhere else, so a credential the writer finds in a workspace never
reaches the provider. Registry authorities stay opaque tunnels. Every
substitution is recorded on the handoff result beside the realized
allowlist, never bodies or token values. The CA and the placeholder mapping
exist only for the run: a placeholder presented to another run's proxy, or to
anything else, authorizes nothing. The identity's token stays on the daemon
host. An injected run mounts no credential volume. The mode is a stronger class than `subscription_contained`,
never a silent downgrade of it, and admission records which one a run had.
The image is unchanged, and the per-bump probe set re-proves that both pinned
CLIs accept the run's CA (Section [5.8](#58-control-plane-trust)). Mechanism
(the trust variables and why the replacing ones are never set, what a
substitution record holds, and how the proxy reads the token):
[`devlog/2026-10-22-1100-proxy-credential-injection.md`](../devlog/2026-10-22-1100-proxy-credential-injection.md).
What the owner gives up is listed under Section [14](#14-risks).

Secret scanning is **best effort**, deliberately. It covers supported text
formats. Size, type, provenance, and publication controls govern opaque
artifacts. Universal detection across arbitrary encodings and images is
impossible; Section [5.15](#515-evidence-and-images) records the image residual.

Every stage also receives an egress profile from control-plane policy. Profiles
sit above the credential-mode floor and represent different risk classes:

| Profile | Access and risk |
| --- | --- |
| `provider_only` | Default in ward mode. The stage run has one host-only network: no direct external path and no guest DNS, and the provider API is reachable only through the daemon's allowlisting proxy. The host gateway remains a network neighbor. The production API is isolated by its loopback-or-Tailscale-owned listener gate (Section [5.2](#52-the-daemon-and-its-supervisor) states its loopback half). Every other host service needs its own declared binding policy, and the ward proxy is the one intentional agent-reachable exception. The profile does not by itself withhold a web search that runs on the provider's servers, as the pinned Claude CLI's does (#1620); the launch decides which roles get that tool (research for the specifier, below). |
| `provider_registry` | Opt-in per project policy; `provider_only` stays the default, and the rules follow the table. |
| `provider_web_read` | Materially wider credential-exfiltration exposure. Read-only HTTP can still exfiltrate through URLs, headers, bodies, redirects, and DNS while the provider credential shares the trust domain. It requires an explicit record of the wider exposure and a small trusted-domain allowlist. |
| `host_open` | A cordoned run's profile on every host, the day-one profile until the network rule is revisited (#3477): the run's processes have the host's network, so anything a tool can read, it can send. Every cordoned role (specifier, researcher, implementer, remediator, reviewer, and shadow reviewer) and every cordoned check in this step records it; none is recorded as `provider_only` or `provider_registry` (revisions 134, 137, and 150). |
| `host_web_read` | A cordoned run's profile if the network rule lands (#3477), held until extra hosts run (revision 137): search and read anything, send nothing. The rules follow the table. |
| Clean verification | No network access, except a macOS verification job's own reserved ports on the host's own addresses, on a slot (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), macOS Execution). Clean verification runs in ward mode. A cordoned check is not clean verification and has its host's network, `host_open` (Cordoned Verification; revisions 137 and 150). |

**A cordoned run's network, in two steps** (revisions 134 and 150; step 1 built
by #3472; step 2 held, revision 137). Step 2 rests on the daemon's host: #3476
serves its page fetch from the daemon's loopback listener and #3477 routes
the run's traffic through the daemon's proxy, and neither exists on another
host. So step 1's open network stays the day-one profile on every host for
every cordoned role and every cordoned check, and
the owner revisits #3476 and #3477, both held on tracker #3462, once extra
hosts run. Its profile names
what the run can reach, and the isolation class recorded beside it names
what holds the agent (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
Runs). The `host_` profiles are cordoned-only, so no cordoned run's egress
record reads as a warded run's, and its credential mode,
`subscription_contained`, is always read with that class.

1. **First, open as the host.** Every cordoned role (specifier, researcher,
   implementer, remediator, reviewer, and shadow reviewer) and every cordoned
   check records `host_open`, without waiting for #3477. Their launches don't
   change: the specifier has no web tool (#1657), the researcher has search as
   its only tool, and both reviewers keep their review tools unchanged. The
   residual is the whole of what the run can read (Section [14](#14-risks)).
2. **Then search and read anything, send nothing,** as designed before the
   hold. Under `host_web_read` the
   run's own processes reach the network only through the daemon's proxy, for
   the provider and the project's declared package registries under the
   `provider_registry` rules below; every other connection and name lookup, and
   every local service outside the run, is refused (#3477). A preview server
   the run starts itself stays reachable to it, a requirement on #3466 and
   #3477 that #3463 didn't measure. The run reads the web through the
   provider's search and a page fetch the daemon runs for it, a GET to any
   site, logged on the run (#3476). It sends nothing itself. The outward
   channels that remain are the fetched URL, the search query, and the
   registries' residual below.

**`provider_registry` rules.** The writer keeps the same single host-only
network and the same daemon CONNECT proxy. The proxy also admits the project
policy's short, declared set of package-registry authorities, consumed read-only
(initially `proxy.golang.org`, `sum.golang.org`, `registry.npmjs.org`,
`pypi.org`, and `files.pythonhosted.org`).

The set is control-plane policy: a writer change to it is publish-blocked like
a protected control-plane path, and a per-project addition is a reviewed operator
change (the operator's own edit, or an approved image-policy adoption card,
Section [5.8](#58-control-plane-trust)) that admits only a public package registry the project's
dependency manifests resolve against. Any other authority is not a registry entry.
Admitting one is a `provider_web_read` decision with that profile's explicit
wider-exposure record, because an arbitrary tunnel endpoint the operator has not
vetted is exactly the attacker-observable host this class excludes.

Under that criterion, the risk class on its merits is:

- No DNS;
- No direct egress;
- No attacker-operated host; and
- Exfiltration bounded to what those registries' own endpoints accept from a
  client the attacker does not control.

The proxy allowlist is per authority, with the TLS server name pinned to the
CONNECT authority, so a registry entry cannot reach a shared-CDN neighbor. The
tunnel cannot constrain HTTP method or path, so a registry that co-hosts a write
endpoint (npm publish) leaves a residual: an injected writer holding an
attacker-supplied registry credential could publish workspace content there.
Section [14](#14-risks) records the residual; a project policy may exclude such hosts. This
exposure is materially narrower than `provider_web_read` and is priced
separately from it, never folded into that record.

**Research for the specifier.** The 1B specifier gets no web tool in either
mode, because it reads untrusted task text and research while it holds the
task, the repository, and its provider credential. No web tool is a requirement
on the specification launch, not a consequence of the profile: the Claude CLI's
search works under `provider_only` (#1620), so the adapter withholds web tools
from the specifier and its conformance record proves that per build (#1657). In
ward mode, the specifier runs under `provider_only`, so the egress proxy also
enforces no direct web access. In cordoned mode (revisions 150 and 155), the
specifier runs on a host under `host_open` without waiting for #3477: nothing
keeps it off the web; its launch withholds web tools (#1657) and receives
research only as stored artifacts, but any tool that sends traffic, its shell
included, has the host's network until #3477. Revision 134 settles cordoned
writers: a cordoned implementer or remediator launch offers search, and the
daemon-run page fetch if it lands (#3476, held with the network's second step,
above). A cordoned reviewer keeps its review tools unchanged, on `host_open`
until #3477 (revision 150). Whether a
warded writer's launch and warded review launches keep provider-side search
stays open (#1659), except for an Antigravity review, which keeps it by the
owner's acceptance (Antigravity: A Sign-In the CLI Holds). The specifier's
research reaches it only as immutable, digest-addressed artifacts, and its
invocations bind to artifact IDs, not live web state. It asks in two typed
forms, and the daemon reinvokes it with the results for a bounded number of
iterations (`specification.max_iterations`):

- **A fetch request** names a URL the specifier already knows. The daemon
  fetches it when the project's research allowlist admits it, such as the
  task's own issue (#748), and returns the page as an artifact. Fetched
  research is provenance-bound, cacheable, and reproducible.
- **A research request** carries research questions (revision 76). The
  **researcher**, a second role in the specification stage, searches the web,
  refines its queries, and returns one **research report**. The specifier
  reads the report and never the pages behind it.

The researcher's rules:

- **It sees only the questions.** Its launch receives the research questions
  and nothing else: no task text, no repository, no task files, no owner
  answers, and no forge or write credential. It holds the provider
  credential of its own selection's enrollment, which may be the specifier's.
  The daemon bounds the questions' count and size and secret-scans them
  before the launch, because they are the one thing that crosses from the
  specifier's run to the researcher's. In ward mode, a leak from the
  researcher's ward exposes at most the questions and that credential. In
  cordoned mode, the researcher has no VM and no network wall (`host_open`
  until #3477), so an injected researcher can also read whatever the host's run
  account can read outside the cordon's denials and send it over the host's
  network (Section [14](#14-risks)). The questions are
  themselves a channel: an injected specifier can write task or repository
  text into them, and they leave as search queries. The bounds and the scan
  narrow that channel and do not close it (Section [14](#14-risks)).
- **Search is its only tool, under `provider_only` in ward mode and
  `host_open` in cordoned mode.** Search as the only tool is a requirement on
  the adapter in both modes, which its conformance record proves per build. In
  ward mode, `provider_only` gives the researcher no network access the profile
  didn't already allow. That the search runs on the provider's servers is a
  pinned-CLI empirical contract, re-proved on every CLI version bump
  ([#1620 note](../devlog/2026-09-30-1020-claude-web-tools-under-provider-only.md)).
  The researcher cannot read a full
  page: for each search it gets the result URLs and titles and the summary
  the provider writes from the pages. Fetching a page from inside a ward
  would be a `provider_web_read` decision with that profile's explicit
  wider-exposure record, and it is not granted. An adapter whose search needs
  an authority beyond its provider's cannot run the warded research launch
  under `provider_only`, so it is not proved for the warded role (Admission).
  In cordoned mode (revisions 150 and 155), the researcher keeps the same
  launch (only the questions, search as its only tool, no repository or task
  files), but runs on a host under `host_open` without waiting for #3477, so
  it has no network wall.
- **The report is input, never authority.** It informs the specification and
  cannot direct it, as with fetched research. The daemon validates the report
  against its schema and stores it under its digest with the questions it
  answers and the researcher's admission. Each finding lists its source URLs
  and an observation time, never a claimed retrieval time
  ([researcher note](../devlog/2026-09-30-1830-researcher-role.md)). Unlike a fetched page, a report cannot be reproduced from
  its sources, so the stored report is the record. A source URL in a report
  is data. It never widens the research allowlist, and the daemon fetches it
  only through an ordinary fetch request the allowlist admits.
- **It is bounded and charged to the task.** Control-plane policy limits the
  research requests in one specification run, the searches in one request,
  and the report's size. A research request adds no iteration of its own: the
  specifier invocation that issued it counted against
  `specification.max_iterations`, and so does the one that reads the report.
  A research launch's active time and usage are the task's, like other stage
  work. The search limit is checked after the launch ends, against the
  harness's per-model usage record, which exists only after the launch
  ([researcher note](../devlog/2026-09-30-1830-researcher-role.md)). So the
  limit does not stop a running launch. A launch over the limit is a failed
  request and its report is discarded. The searches it made stay spent and
  are charged to the task. The stage's active-time budget is the only thing
  that stops a running launch. Research requests from
  one specifier invocation run one at a time.
- **A failed request fails safe.** A research launch that fails, goes over a
  limit, or returns an invalid report hands the specifier a typed failed
  request in place of a report, and the specification run continues
  (Roles and Launch Shapes). So does a researcher with no lineup line or a
  failed admission. The specification's recorded inputs list every request
  and its outcome, so spec approval shows research that failed. A missing
  line, a failed admission, or a quota, credential-expiry, or capacity
  failure also raises a `system_health` item naming the role, so missing
  research is never silent (Admission).

The `specification.research` policy key selects the path (Section
[5.12](#512-workflow-definition-initiators-and-artifacts)). Its `researcher`
value asks work from the researcher role, so the role then needs a lineup line
(Admitted Agents).

In ward mode, this keeps the broadest credential-exfiltration surface away from
the injection-exposed stage; in cordoned mode, the split still keeps web tools
out of the specifier's launch and keeps repository and task context out of the
researcher's. The rejected alternatives are in the
[researcher note](../devlog/2026-09-30-1830-researcher-role.md).

**Only shared resources bound throughput, never the project or the process**
(revision 125; not built yet, Stage 2 of tracker #3201). A task waits only for
a resource limit or for its own project's state. The limits are five: the
instance's memory budget (Machine Capacity below); each usage
pool's limits, its parallel executions and its calls per judgment site (item 2
below); the macOS verification executor's slots (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), macOS Execution);
the image builder limit (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Project-image
upkeep); and the cordoned count on each host, which covers every cordoned
launch (every role and every cordoned check) and no call launch, beside which
a host's memory pressure holds new launches (Machine Capacity; revisions 134,
137, 150, and 155, #3471, #3423). Every container the daemon starts on its own counts against the
memory budget, and only a command the operator runs by hand stays outside it
(Stage 1 of tracker #3201). No daemon-wide lane makes one task's long work wait
behind another's, and no lock that tasks share is held across a network call.
With one instance the limits span every project, and there is still no
coordinator across instances (Machine Capacity).

Provider concurrency has two independent controls, one on the identity and
one on its usage pool. The records that carry them, `AuthIdentity`,
`UsagePool`, and `ClientEnrollment` with its generations, are defined in
[`daemon/internal/domain/`](../daemon/internal/domain/) (`auth_identity.go`,
`usage_pool.go`, `client_enrollment.go`).

1. Auth-store mutation, including refresh, login state, configuration writes,
   and store replacement, is serialized per identity: the one lease fences
   every enrollment's store, and every fence names the enrollment id,
   generation, exact store locator, and store manifest digest. An execution never holds this lease for its
   whole run, because the parallelism limit below could then never admit a
   second execution. A mutation still excludes or fences every running
   execution (#1585). An Antigravity enrollment's only store mutation is its
   sign-in, which the lease keeps apart from every run (Antigravity: A Sign-In the CLI Holds).
2. Inference execution has a separate parallelism limit, declared on the usage
   pool and counted per pool (revision 72). The provider enforces quota and
   rate limits on the pool, not on one credential, so two credentials on one
   pool (two clients on one subscription, or keys under one organization in the
   held `api_key_isolated` mode) share one limit. Every stage launch that
   draws on a pool holds one slot from its admission until its run is proven
   ended: the specifier, researcher, implementer, remediator, reviewer, and
   shadow reviewer alike. A warded stage launch holds its slot until the daemon
   proves every container of the launch absent, the point its memory
   reservation also ends (Machine Capacity). A cordoned launch of any role
   holds its slot from admission until the daemon shows that no process of the
   run is alive (Section
   [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), The First
   Ward Gate; revision 150). A research launch starts only after the specifier
   invocation that asked for it has ended, so a specification run holds one
   slot at a time. A call launch takes no slot, because a one-turn call queued
   behind hour-long stage runs would stall adjudication and naming. How many
   calls a Section
   [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)
   site runs at once is a second limit the operator sets on the pool, starting
   at one, so calls can exceed a pool's parallel limit by at most that many
   requests per site that draws on it. A call to a busy site waits its turn and
   never returns the site's fallback because another task is calling (revision
   125). The operator records each pool's limits. Each daemon instance counts
   only its own slots, so instances that draw on one pool (`prod` and `dev` on
   one subscription) split its limit between the limits they record, and the
   operator keeps their sum within what the provider tolerates. There is no
   coordinator across instances, for the reason Machine Capacity gives. Setting
   and raising a limit: [`daemon/README.md`, Set A Usage Pool's Parallel
   Limit](../daemon/README.md#set-a-usage-pools-parallel-limit).

If only one execution is safe, scheduling shows that constraint instead of
hiding it in a lock. The `api_key_isolated` escape, an explicit mode and never
a silent fallback, is held with `subscription_injected` (revision 103).
Vendor tooling stays native and unmodified.

#### Machine Capacity

The daemon's host, which runs every ward, is a scheduled resource of its own,
separate from every provider's (revision 72), and so is each extra host,
which runs cordoned launches only (revision 137). Pool limits bound how much inference an account
runs at once. They say nothing about whether the host has the memory
those containers need, and with several accounts their limits can add up to
far more than one machine holds.

- **Every ward container has declared limits.** The ward launches each
  container with an explicit CPU cap and memory limit, never the runtime's
  default. A stage launch declares one size for its long-lived container (the
  agent for a ward role, the review container for a review; the research
  launch is a launch class of its own, sized without a repository) and runs its
  short helpers (seeders, observers, the exporter) inside that reservation,
  because they run one after another within the launch. A verification job
  declares one size for its command containers, which also run one at a time.
  So no launch or job ever runs two container VMs at once (the order:
  [VM overhead note](../devlog/2026-11-02-1210-vm-overhead-reservation.md)).
  Sizes are control-plane policy per launch class, and project policy may
  raise a project's writer and verification sizes for heavy builds.
- **A memory budget bounds them; CPU is only capped.** Each daemon instance
  has a budget in memory. Before a ward stage launch or a verification
  job starts, the daemon reserves its declared memory plus one per-VM overhead
  against the budget, in the same transaction that takes the launch's pool
  slot when it has one (verification draws on no pool); this sum is the
  launch's reservation (revision 105). Every other container the daemon
  starts on its own, such as an image upkeep build and its probes, a ward
  proof pass, or a model discovery probe, reserves the same way (revision
  125). Such work may run two VMs at once, as a proof pass does, and
  reserves one overhead for each. The full declared size stays reserved,
  never a recorded peak, because a container's VM keeps the memory a build
  touched until the container is deleted, and one overhead per launch covers
  it because its containers run one at a time. CPU caps are not reserved and
  may add up past the host's cores: an agent spends most of its run waiting
  on the model, and CPU contention slows a run while running out of memory
  breaks the host.
  The reservation ends once the daemon proves every container of the launch
  or job absent. Cleanup that fails after that (clean roots and volumes,
  Section [5.8](#58-control-plane-trust)) stays open for recovery on its own and holds no capacity. A
  launch that doesn't fit leaves its intent pending under a visible
  machine-capacity hold, the way an exhausted execution limit shows its own
  hold; it is never a lock wait.
- **Waiting launches go oldest task first.** When memory frees, the daemon
  grants launches waiting only on memory in the order their tasks were
  submitted, and a launch that doesn't fit yet holds back the ones behind it.
  So a task's review or verification goes ahead of a newer task's first
  writer run, work doesn't pile up half done, and no launch waits forever
  behind a stream of smaller ones. The memory this leaves idle is at most one
  launch's reservation. A launch still waiting on its pool slot joins the
  order only once the slot is free, so one full pool never holds up another
  pool's work. The daemon's own work waits ahead of every task launch, and
  among itself in the order it first asked, so a task launch never passes it
  even when the launch would fit: it has no task to order it by, and it is
  often what a waiting launch needs, such as the proof pass for the launch's
  image (revision 125).
- **A launch that can never fit fails at once.** Every such check compares
  the declared size plus the per-VM overhead with the budget. Project policy
  that declares a size whose reservation is larger than the instance's whole
  budget does not resolve, and the error names the size, the overhead, and
  the budget. A launch whose reservation is larger than the whole budget
  (after the operator lowers it, for example) raises an `execution_failure`
  item that names its size, the overhead, and the budget, instead of waiting
  under a hold that can never clear.
- **A too-small container is a named failure.** A container killed at its
  memory limit fails its attempt as that failure, recorded with its declared
  size, and its card offers a retry at the next larger size policy allows
  (Section [4](#4-the-attention-model)). So a size set too small costs a card and a retry, not an
  unexplained failed stage.
- **Sizes start safe and follow evidence.** Only `prod` has a default
  budget, half the host's physical memory, which the operator may raise. A
  `dev` or `ephemeral` instance declares its own, because it shares the host
  with `prod` and two defaults of half would already fill it. Control-plane policy
  holds a starting size per launch class. Each launch records its declared
  size, how it ended, and its peak memory where the runtime reports it, so
  sizes are tuned from recorded runs, not guessed. Setting the budget:
  [`daemon/README.md`, Bound Container Memory](../daemon/README.md#bound-container-memory).
- **The per-VM overhead is a fixed policy value per runtime.** Control-plane
  policy holds one overhead per container runtime, recorded with the runtime
  version it was measured on, and never measured at conformance time.
  Another runtime, or a new version of this one,
  records its own value before it runs launches under a budget. A host whose
  runtime and version have no recorded overhead is eligible for no launch,
  rather than reserving a guess, and a launch that this leaves with no
  eligible host raises an `execution_failure` item naming the unrecorded
  runtime version. Recorded peak memory
  per launch is the evidence for revising the value. The measured overhead,
  the value chosen, and why it is fixed:
  [VM overhead note](../devlog/2026-11-02-1210-vm-overhead-reservation.md).
- **Waiting on the operator costs nothing.** Every container belongs to one
  stage invocation and is deleted when that invocation ends; none stays alive
  while a task waits on a human (revision 1 item 6). So open tasks are not
  bounded by the machine, and neither Freeside nor the plan caps them
  system-wide.
- **A count per host bounds cordoned runs, not the memory budget**
  (revisions 134, 137, and 150, #3471, tracker #3619; the count per host built
  in #2166 and the pressure hold in #3423). A cordoned launch of any role or a
  cordoned check (Section
  [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
  Runs and Cordoned Verification) has no VM, so it reserves nothing against
  the budget; a ward-mode launch or verification job still reserves against the
  memory budget as above. One count per instance and per host bounds how many
  cordoned launches (every role and every check) run there at once. It has a
  built-in default, which the operator may override, because a number set by
  hand on every host is per-host hand work. A launch that no eligible host has
  room for leaves its intent pending under a visible hold that names the count,
  never a lock wait, and joins the oldest-task-first order above. While a
  host's memory pressure isn't normal, the host takes no new launch, and
  the runs already there carry on, never killed (#3423); #3596 measured
  that a launch reads the host's pressure as the run account does outside
  it. The count is a count, not a measurement: it can't see what each run's
  builds use. The evidence for its default is the Density sections of
  [`docs/spikes/cordoned-writer.md`](spikes/cordoned-writer.md), where eight
  cordoned writers held normal memory pressure on the reference host, the
  CLI adding about 125 MiB each, and writers are CPU-bound as wards are, the
  host's CPU saturating by four writers' builds
  ([`docs/spikes/ward-density.md`](spikes/ward-density.md)), and of
  [`docs/spikes/cordoned-verifier.md`](spikes/cordoned-verifier.md) (#3526),
  where four checks of the recipe's Mac build ran beside four cordoned
  writers, each check about 1.8 times as slow as one alone and each writer
  about 1.3 times, with no failure.
- **Calls and hand-run commands stay outside.** A call launch runs on a host
  with no container and reserves nothing, and on an extra host it takes no
  place in that host's cordoned count (Roles and Launch Shapes; revision
  155). Only a command the operator
  runs by hand, such as onboarding (its image builds, their probes, and the
  retained local registry), runs outside the budget, when the operator
  chooses to run it (revision 125; not built yet, Stage 1 of tracker #3201).
  Until then, every container that is not part of a stage launch or a
  verification job runs outside it as well.

The budget is a scheduling bound, not a measurement. The runtime enforces each
container's limits, and the budget keeps the sum of the launches'
reservations, each declared size plus its VM overhead, within what the operator
declared. It can't see other load on the host, so an operator who also uses the
machine interactively declares a budget that leaves room for that use.

Instances that share a host split it between their budgets. An instance
reserves only against its own budget, because it can't see another instance's
containers, so the operator keeps the budgets of every instance on one host
(`prod`, `dev`, and any `ephemeral` runs, Section [10](#10-operations-and-onboarding), Environments) within
what the host holds. Freeside has no host-wide coordinator across instances:
it would add state shared across the instances that the environment tiers keep
apart on purpose. The cordoned count is per instance and per host for the
same reason, so instances that share a host add their counts, and the
pressure hold, which reads the host itself, is what holds them together
there.

Wards run on the daemon's host only until a later revision (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution Hosts;
revision 137), so the memory budget is that host's alone. Revision 94's
budget per execution host, with its per-VM overhead per runtime (revision
105), served wards on other hosts and left with them; it stays in the
history. The waiting order stays oldest task first across hosts, with one
addition: a launch at the head waits only for the hosts it is eligible for
and never holds back a launch that is eligible only for hosts the head
cannot use.

#### Admitted Agents

Freeside admits what an agent consumes by digest: the
base commit, the prompt package, the vendor instructions, the policy, the
input artifacts (Sections [5.8](#58-control-plane-trust), [5.9](#59-durability-effectively-once), [5.12](#512-workflow-definition-initiators-and-artifacts)), and the agent's own
configuration: which credential, harness, model, and effort it runs. An
**agent selection** is the tuple `{enrollment, model, effort}`, with no role
(revision 111):

- The **enrollment** is the credential an authenticated operator chooses
  (below). It carries the account, the harness client kind,
  the route, and the auth method, so it fixes the harness and the usage pool.
- The **model** is one the enrollment's harness reports.
- The **effort** is one of the levels the harness reports for that model.

Models and their effort levels are discovered from each harness and stored
per enrollment as daemon state, a record and not configuration. The daemon
runs discovery itself, never from what a task's ward run reports, and
validates the catalog when it writes it. The committed
tree keeps what is authority over them: an adapter pin per client kind, each
route's terms basis, and an optional allow or deny list over discovered
models. A new combination of enrollment, model, and effort therefore needs no
tree edit and no daemon restart. Discovery only makes a combination
selectable; it never selects one.

A selection's source uses names: the enrollment's name, the model id, and the
effort level. The canonical body, which is what gets hashed, holds the
resolved enrollment id, the model id, the effort level, and the adapter pin
the enrollment's client kind resolves to, so a changed pin is a changed
digest. Names are never part of a digest. Resolution validates the join: the
model is one the enrollment's harness reported and the tree's list allows;
the effort is one that model reports and the adapter can send; the tree
carries the enrollment's route and an adapter pin for its client kind; and
the enrollment's identity is enabled.

"Harness, model, effort" is how a client renders a selection. A **lineup** is a
policy's map of roles to selections and prompts: each line names one role, its
default selection by names, and the prompt it runs. The prompt resolves to a
digest when the tree loads; the selection resolves at admission, against the
enrollment's current catalog. A **role** is one agent activity, finer than a
stage (Roles and Launch Shapes, below). The harness comes with the enrollment:
a GPT role may run through Codex or pi, and a Claude role through Claude Code.
Harness is never a setting apart from the enrollment.

The deployment lineup holds the defaults: one line for every role that policy
asks work from. A project lineup overrides single roles. A role needs a line
only while policy asks for its work:
the shadow reviewer at a zero shadow rate, the drift auditor with its key unset,
and a role whose work is not built yet are off, not unbound. One role never
falls back to another role's line: a remediator with no line does not borrow the
implementer's. A wardless role may carry, beside its one line, at most one
optional shadow line naming a second selection and prompt (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)). A
project lineup overrides it per role like the primary line, and a shadow line is
never a fallback for a missing primary line. The specifier's line may carry
optional **escalated lines** (revision 106). Each names one enrollment the
specifier can run on, its lineup enrollment or one the routing policy orders
for it, and the model and effort it escalates to on that same enrollment.
That pair is the line's **escalated counterpart**: the same enrollment, so the
same adapter, credential, and pool, and escalation changes only the model and
effort. They keep the line's prompt. The triager
chooses the tier for each task (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry),
Specifier Triage). A project lineup overrides them like the primary line,
and the pairing is checked on the resolved lineup: when the specifier
carries escalated lines, a project that overrides only the primary line onto
an enrollment that no inherited escalated line names is refused. No other role carries one. How a lineup encodes the lines
belongs to the lineup contract (#1421). The role list
is closed, so a lineup line naming an unknown role is rejected, and it grows by
plan revision (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)
holds the list).

Each role has its own prompt, one named document in the prompt package,
admitted by its own digest. A second version of a prompt is a separate named
prompt beside the first, and the lineup line is the only pointer to which one
runs. Prompts carry no per-model or per-harness overlays. A ward role's
harness-specific text already has a carrier, the vendor instructions (Section
[5.8](#58-control-plane-trust)). A call has no such carrier: nothing harness-specific reaches it but
its prompt, so a call prompt that must differ by harness is a second named
prompt. A site's fixed output-shape instruction (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)) is the
daemon's and belongs to the site. It is the same under every selection and
lineup line, so it is not an overlay. An overlay would make one prompt name
mean different text under different selections, which breaks the prompt digest
as a comparison key.

The project lineup, or the deployment lineup beneath it, is the only standing
selection. Two narrower selections choose a tuple for less than a role's
standing default. Every selection, standing or narrow, resolves against the
same tree, so none can run a harness build the tree does not pin or a model
its list refuses. Neither narrower selection changes the lineup, and each
selects a tuple only: the role's prompt stays the one its lineup line names.

- **A task line** picks the selection for one ward role in one task (revision
  73), so the operator can run one task on Codex and the next on a second
  Claude subscription without editing a lineup. It covers the specifier,
  implementer, remediator, and reviewer. The shadow reviewer and every
  wardless role stay on the lineup, because their comparisons key on the
  lineup line (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)) and a per-task selection would split them.
  The researcher stays on the lineup too (revision 76), for a different
  reason: no task has needed its own researcher selection yet. A task
  records one line per role, and one role never borrows another's line; a
  client may still set several lines from one choice, such as one writer
  selection for the specifier, implementer, and remediator. Apart from the
  router-sourced lines the routing policy writes (below) and the
  triage-sourced specifier line the triager writes (Section
  [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry),
  Specifier Triage), only an authenticated operator sets a task line: at submission (`freesided submit`
  or `submit_task`), when starting a `task_proposal` card (Section [4](#4-the-attention-model)), or later by a recorded operator command while no attempt
  of that role is running. A `submit_task` from a `submit_only` device
  (Section [5.14](#514-client-synchronization-and-conversations), Devices,
  Commands, and Caches) may carry task lines too, because that device is
  the operator's, paired from the daemon host (revision 154). Such a line
  is a choice among the selections the operator already admitted, and
  admission refuses it as it would the same line from any other device;
  the device can't change a line after submission. Whatever holds the
  device's token makes that choice, so it chooses which admitted credential
  runs. A token holder that reads an issue or repository text may be
  steered by it, the one way such content can reach a line; the owner
  accepts that residual (Section [14](#14-risks)). A change records a new line that supersedes the
  role's last one and never edits it, so the line an admission cites stays
  the choice that authorized that attempt. Intake from an issue, a label, or repository
  content never sets one by itself, because choosing a selection chooses which credential
  runs (Section [5.8](#58-control-plane-trust)). The triager reads issue
  content, but its answer chooses only a tier of one role, between selections
  paired on one enrollment, so it never chooses a credential; under a
  routing policy the router still picks the pool (revision 106). Each
  admission reads the task's current lines, so a
  change applies from the role's next attempt. A task line whose selection no
  longer resolves (its model left the harness's catalog or the tree's list
  refuses it), or whose identity is disabled, fails that role's admission
  and raises the ordinary card; it never falls back to the lineup.
- **The Section [4](#4-the-attention-model) alternate-agent card** is the one per-attempt selection:
  a recorded choice for one attempt, for a stage attempt and for a call
  alike. It overrides a task line for that attempt only, except that a move
  of a task parked on a quota failure re-pins its router-sourced lines
  (Section [4](#4-the-attention-model); revision 103). It never selects
  the researcher: a failed research request fails safe and blocks no stage
  (Roles and Launch Shapes), so there is no blocked attempt for the card to
  retry and only the lineup picks that selection.
- **A routing policy** (revision 99) is the standing rule for which usage
  pool a new task runs on, and so which enrollment each role's task line
  names, when the operator has not chosen one. It is an
  operator setting of the deployment, not a lineup line: it orders, per
  role, the enrollments the router may choose among. A router-sourced line
  keeps the model and effort of the role's lineup line and changes only the
  enrollment, and an enrollment whose catalog cannot serve that model and
  effort is not a candidate for the role. This is narrower than an order of
  agents, which could put a different model on each pool (revision 111):
  routing moves a task between credentials, and a different model for one
  task stays the operator's task line or card choice. Its one mode is drain-first by reset
  (revision 107): a new task goes to the pool whose weekly window resets
  soonest, so the allowance that expires first is spent first, unless the
  operator names a drain-first account in the policy, which takes every new
  task it can serve. The router ranks a role's candidate pools in three
  tiers (the drain-first account, then pools with a known weekly reset,
  soonest first, then the policy's order) and passes over a pool whose
  window for the model it is read for is marked exhausted.
  A window is marked exhausted by a provider refusal (a
  quota failure, Section [4](#4-the-attention-model)) or by a usage observation the collector
  reports as exhausted (usage observation, below), and the mark clears at
  the window's reset time or on a fresh reading that says otherwise.

  The router chooses once per task (revision 103). At the first admission
  of the task's first task-line role that has no operator line, it picks
  one usage pool, then writes a router-sourced line for every task-line
  role without an operator line, naming the enrollment the policy orders
  for that role on that pool. A role whose order holds no candidate
  enrollment on that pool keeps its lineup selection, and an operator-set
  line always wins. Choosing
  per role would let review run on one subscription after implementation
  used up the other. A task the triager escalated (Section
  [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry),
  Specifier Triage) is routed only among pools that hold an escalated
  counterpart, and never drops to the standard tier on its own (revision
  106). Every other role follows the pool the router picks, and the specifier's
  router line names the escalated counterpart of the first ordered
  enrollment on that pool that has one, supersedes the triage-sourced line,
  and cites it. When every candidate pool is marked exhausted at a task's first
  admission, the router picks none: the role parks until the earliest reset
  and the router then chooses, and with no known reset the ordinary quota
  card is raised (Section [4](#4-the-attention-model)).

  Tasks already running stay where they are. Later admissions read the
  lines, so every role of the task with a selection on that pool stays on it
  until the alternate-agent card or an operator's line change supersedes
  it. A later role whose model window on the pinned pool is exhausted parks
  until that window resets, as a quota failure does (Section
  [4](#4-the-attention-model)), and never reroutes. Section
  [14](#14-risks) (subscription-terms drift) gives the terms-risk reason
  for pinning a task and never failing over. Every selection the router
  writes cites the policy revision, which tier chose the pool, the
  readings whose resets ranked the candidates, and any mark it passed over
  with the enrollment it passed over, and shows on the task's timeline and
  cards. An authenticated operator sets the policy from a client or the
  CLI, and each change is a new revision that supersedes the last and never
  edits it, as a task line is. The policy is an operator setting rather
  than control-plane configuration for the reason a task line is: it
  chooses among enrolled credentials, within what the committed tree
  allows, and approves none. Mechanism: the full ranking rules and the escalated-task
  candidates are in #2393's contract and the
  [drain-soonest note](../devlog/2026-11-03-1111-drain-soonest-reset.md);
  the commands are in
  [`daemon/README.md`, Set The Routing Policy](../daemon/README.md#set-the-routing-policy).

The enrollment, the tree's fragments, and the discovered catalog:

- **The enrollment** is a record, a `ClientEnrollment`: one `AuthIdentity` ×
  one harness client × one route × one auth method, carrying
  `credential_mode`. One identity
  has many enrollments (pi and the Codex CLI on one ChatGPT subscription are one
  identity, one lease, one budget, and two enrollments with distinct sanitized
  stores).

  The revision 36 rule holds: an account binding is unique across identities,
  and every enrollment and generation carries the account binding its identity
  carries. Enrollment, adoption, reconstruction, and admission reject a second
  identity for one account, and they reject a credential whose account differs
  from its identity's. So one subscription never holds two leases or two
  budgets, and no usage is attributed to the wrong account. An Antigravity
  enrollment's binding comes from the operator, because no interface names
  the account (Antigravity: A Sign-In the CLI Holds).

  Every successful store mutation (login, refresh, re-enrollment) appends an
  immutable generation entry (lease fence, store manifest digest, account
  binding, token expiry) under the enrollment and changes no selection; admission
  records the generation it mounted. The stage receives a daemon-owned,
  single-route store, never a harness's multi-provider home. An Antigravity
  generation carries no manifest digest or expiry, and its stage gets the
  CLI's own home, read-only (Antigravity: A Sign-In the CLI Holds). The identity
  keeps the account binding, the usage pool, the budget, the mutation lease,
  and the operator's `enabled` and `cost_owner`; client facts belong to the
  enrollment and its generations
  ([`daemon/internal/domain/auth_identity.go`](../daemon/internal/domain/auth_identity.go),
  [`client_enrollment.go`](../daemon/internal/domain/client_enrollment.go)).
- **A route** is a content-addressed fragment in the tree with a stable
  logical id that carries the service, its endpoints, and a dated terms
  basis. An enrollment names its route; editing an endpoint or the terms
  changes the route digest, never the enrollment.
- **An adapter** is a content-addressed fragment in the tree, pinned per
  client kind: each enrollment's client kind resolves to one adapter pin. It
  names the Freeside adapter build and the exact harness build it pins, and
  it declares the launch capabilities it honours in a closed vocabulary of
  its own, the call launch below among them. The instruction mechanism is
  derived from the adapter and never selected by policy.
- **The discovered catalog** is the models an enrollment's harness reports
  and, for each model, the effort levels it accepts (for example, the Claude
  CLI's init record lists its models, and the Codex app server answers
  `model/list`). The effort vocabulary is these per-model levels, not one
  fixed list across vendors. The tree's optional allow or deny list over
  discovered models is its only say over them; an Antigravity enrollment's
  discovery also keeps Google's models only (Antigravity: A Sign-In the CLI Holds). A model the harness stops
  reporting leaves the catalog at the next discovery, which withdraws it
  from new selection. The adapter translates the requested effort, and the
  run records both the requested value and the effective native value. A
  clamp is rendered as `max → xhigh`, never silently.

The fragments' fields:
[`daemon/internal/domain/agent_fragment.go`](../daemon/internal/domain/agent_fragment.go).

Fragments and the model list are operator-authored authority, so they are
configuration in the tree. Identities, enrollments, generations, discovered
catalogs, admissions, and observations are facts, so they are records. A
record of a past selection is never upgraded through current configuration,
and a selection stays a choice among records that the tree bounds, never
configuration itself.

#### The Stage Owns the Launch

Specification, implementation, and review each
define a launch: writer or read-only, output contract, severance, session
mode, and an auxiliary-inference policy (`forbidden`, `declared`, or
`observed`). Specification also defines a second, narrower launch for its
researcher, the research launch (Roles and Launch Shapes). The adapter maps
the launch to harness-native controls or declares that it cannot. So any stage runs on any adapter whose proved
capabilities cover its launch, and a selection carries no role. Review requires
`forbidden`; the Claude baseline runs `observed`. An Antigravity review
can't meet it either: the owner accepted its provider-side web search and
subagents (Antigravity: A Sign-In the CLI Holds).
A selection narrows behaviour inside a stage. It never waives or widens the
stage's floors: no GitHub write credential in a workspace, publication
credentials withheld, review's fresh context and read-only workspace,
head invalidation, and the role capability ceilings all hold whatever
the selection.

#### Roles and Launch Shapes

A role owns a prompt and a lineup line, and it sits above stages and sites. A
stage may hold several roles: specification holds the specifier and the
researcher, implementation holds the implementer and the remediator, and
review holds the reviewer and the shadow reviewer. Every role in a stage runs
a launch that stage defines, under that stage's floors. Only specification
defines more than one: the specifier runs the specification launch, and the
researcher runs the research launch below. A role may span
several Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) sites: the publication author has two. Each site keeps
its own authority contract, whatever role it belongs to (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)). Sites are not folded into stages, because a site's authority
contract is what bounds a model answer and a stage has none to give it.

There are two launch shapes. The **stage launch** is the one above: a
workspace, tools, and the runner class its mode gives it, either the cordon in
cordoned mode or a ward in ward mode (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned Runs;
revision 150). The research
launch is a stage launch with less in it, not a third shape. The **call
launch** is the shape of every Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)
site: no tools of any kind, no workspace, one turn, Freeside's prompt, the
site's fixed instruction where it declares one, and no other instruction,
structured output, no saved session, and no user or host configuration. The
harness runs in an empty directory the daemon creates, in an environment the
daemon builds from nothing, with its update, telemetry, and other non-inference
traffic switched off. It receives one credential for one route and never reads,
refreshes, or writes a credential store.

**Where a call launch runs** (revision 155; a call on an extra host is not
built yet). A call launch may run on any eligible host (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution Hosts,
Placement). On the daemon's host the daemon starts it, as today, outside any
runner class. On an extra host the program that starts runs does that work
for the daemon: it builds the same empty directory and environment and
starts the harness under the cordon, as it starts every cordoned launch
there, and the call's credential reaches it as its harness's launch
credential does (How each harness's credential reaches a launch on an extra
host, above). The shape and its per-build proof are the same on every host, a call
takes no place in a host's cordoned count (Machine Capacity), and its record
names the host it ran on. The daemon's host stays able to run every call: a
call there needs none of the conditions that make a host eligible for
cordoned work, so placement falls back to it whenever no extra host can take
a call, and a call never waits for the fleet. Nothing moves a running call. A
call lost with its host fails like any failed call, and its site returns its
fail-safe. Which eligible host takes a call, and whether a host's pre-job
probe precedes each call there, are the call-placement unit's to settle. The
answer a host returns is untrusted input: the daemon validates
it against the site's schema and bounds it by the site's authority contract
on its own host, as it does every answer.

One host file can survive all of that. A harness may keep loading an
administrator policy that no launch flag switches off, as Claude Code does with
its managed settings. The call launch proof is per build, so the proof itself
cannot see that file. An extra host is covered by an absence check instead: it
takes a harness's call launches only while its current proof shows that
harness's administrator policy file absent, and a host that has one is closed
to those call launches alone (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution Hosts,
Host states; revision 155). On the daemon's host the file stays a stated
residual: how a call launch there binds, fences, or excludes it is not settled
here (#1424).

What the role's agent can touch picks the shape. A role whose agent has no
tools and no workspace is a **wardless role**: it runs on a host under the
Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) inference contract. A role whose agent has either is a **ward
role** and runs under the runner class its mode gives it: the cordon in
cordoned mode or a ward in ward mode, for every stage role alike (specifier,
researcher, implementer, remediator, reviewer, and shadow reviewer; Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned Runs;
revisions 134 and 150). The name stays for both. The two kinds of role are safe
for opposite reasons. A wardless role cannot act, so its only output is a
schema-validated answer bounded by its site's authority contract. A ward role
can act, so a runner class holds it: a ward's VM, or the cordon's proven
denials and handoff. One arrangement cannot serve both: a tool-using role
with no runner class would be unheld, and a call in the ward would add nothing
the no-tools proof does not already give while making every judgment call
wait on a container and tying the daemon's fail-safe behaviour to ward
availability. A call on an extra host does start under the cordon, because
nothing starts there without a runner class, but the no-tools proof is
still what makes it safe:
it waits on no container, and it never waits for the fleet, because the
daemon's host can run it (Where a call launch runs, above). A call already
running on a host that is lost still fails, and its site returns its
fail-safe.

The **research launch** (revision 76) is the researcher's. It runs under the
class its mode gives it (cordoned on a host under `host_open` in cordoned
mode, or in a ward under `provider_only` in ward mode; revisions 150 and 155),
read-only, in a fresh context with no saved
session, and its output contract is the research report's schema. Its
workspace is empty: no repository and no task files. The research questions
are its only input, web search is its only tool, and the research report is
its only output. In ward mode it has its own launch class and declared size
(Machine Capacity); in either mode it takes a usage-pool slot like any stage
launch, and in cordoned mode it counts against its host's cordoned count. The
specification stage's floors hold for it, and it widens none of them. The
researcher is a ward role because its agent has a tool. Admission applies to
it unchanged.
The Claude CLI's search is a side request (#1620), so two things are
decided when the adapter is built and tested (#1657): the launch's
auxiliary-inference policy, and whether that request's model can contradict
the admitted model.

Whether a failure blocks the run or returns a declared fail-safe is a property
of the role, not of the launch shape. The task namer fails safe to the
identifier fallback; the triager fails safe to the escalated tier (revision
106); a failed adjudicator call or invalid answer set sends its
whole batch to human attention, while valid answers are accepted per finding;
the researcher's fail-safe hands the specifier a typed failed
request; every other ward role's failure blocks its stage.

#### Admission

Admission puts a selection through the five steps admission already applies to
every other input:

1. *Resolve.* Resolve the enrollment and the adapter pin its client kind
   resolves to, and the model list, against one control-plane revision;
   resolve the model and effort against the enrollment's current discovered
   catalog; build and hash the canonical body; and validate the join. A model
   the catalog no longer carries, or the list refuses, withdraws the
   selection from new admission; its history keeps the tuple by digest. A
   proposal binds the selection and its digest and goes stale if either
   moves.
2. *Selected.* The role's lineup line names the selection, a task line names
   it for this task's role, or the Section [4](#4-the-attention-model) alternate-agent card records it as
   this attempt's choice. The admission snapshot says which.
3. *Proved.* Runner conformance holds (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), unchanged), and the adapter
   build's conformance record has proved capabilities covering the launch. That
   record is one per build, produced by the stage contract suite. It proves the
   store contract too: a sanitized single-route store, read-only to the agent,
   daemon-owned refresh under the identity lease, refresh hosts reachable by the
   daemon only, and harness update and telemetry hosts absent from the proxy
   allowlist. An Antigravity enrollment's record proves a read-only home in
   that store's place (Antigravity: A Sign-In the CLI Holds). This rule is the
   gate for a cordoned launch of any role and harness (revision 150): a harness
   runs a role cordoned only when its adapter build's conformance record covers
   that cordoned launch, including the review floor for a cordoned reviewer
   (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
   Cordoned Runs). When a cordoned-mode project's selected reviewer has no
   conformance record covering the cordoned review launch, review is refused
   under a visible hold and never moved to a ward. A shadow reviewer whose
   harness has no such record is refused under its own visible hold and never
   holds the routed review. Until a cordoned Codex review launch passes
   conformance, a cordoned-mode project needs a Claude reviewer (a
   same-lineage pairing when Claude also writes, which Section
   [7](#7-review-policy) allows and records visibly on every card and record).
4. *Credentialed.* The enrollment has a valid generation: its current one, not
   retired, revoked, or marked by the credential-integrity probe. The
   enrollment's auth method says whether expiry is observable
   ([`client_enrollment.go`](../daemon/internal/domain/client_enrollment.go)).
   Where it is, the generation records the expiry, and the expiry
   must cover the attempt deadline plus margin; otherwise the daemon refreshes
   first. This rule, not trust in the harness, is what contains a harness that
   fails against a read-only store at refresh time. Where
   expiry is not observable, the generation records no
   expiry and no refresh exists; an authentication failure at use fails the
   attempt closed and raises the existing revoked-identity marker. An
   Antigravity enrollment always takes this branch.
5. *Snapshot.* `ExecutionAdmission` records the selection digest, the launch digest,
   the lineup revision, the selection source (the lineup, a task line, or the
   alternate-agent card, with the id of the task line or card record that
   chose the selection; revision 73), the model id and the requested and
   native effort the launch passes, the enrollment id and generation, the
   store manifest digest, and the effective egress allowlist
   (`AdmissionAgentBinding`,
   [`daemon/internal/domain/execution.go`](../daemon/internal/domain/execution.go)).
   Whether the attempt ran attended is a fact of its operating mode (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)), not
   a field of its own (revision 97).
   It derives its existing fields (identity, image, credential mode, endpoints,
   instruction delivery) from them. Reconstruction reads by digest and rechecks
   the derivations. An Antigravity admission records no store manifest
   digest.

A selection that passes those five steps runs under the deployment's operating
mode (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)) from its first launch. There is no attended
first run and no unattended-eligible mark (revision 97; why:
[drop-attended-first-run note](../devlog/2026-10-24-0927-drop-attended-first-run.md)).
The operator's look is after the fact, where it already was for a
call: the admission snapshot names the selection, the launch, and what
selected them, and the run record shows what the agent did.
What bounds a bad new selection is what bounded it under the mark: the runner
boundary (cordon or ward), the hostile import, verification, review, and the
human merge gate.
An operator who wants the look first runs the deployment in `attended_dev`,
or runs a new reviewer or judgment line as a shadow first (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)); neither is a gate.

Harness × model is not pre-proved: a request works or fails closed against
the stage's output validation. An observed model, serving
operator, or route that contradicts a pinned admitted value fails the attempt as
a durable contradiction, never a log line. Pre-proving a rolling upstream would
be fiction, so records claim only what the route exposed.

A wardless role is admitted through the same five steps, as one **wardless
admission class** shared by every judgment role (revision 64 introduced it for
the publication author; its "admitted inference driver" is the adapter here,
and its "prompt-package digest" is the role's prompt digest). Stage admission's
ward-only parts fall away or change hands, and nothing else does:

- *Resolve* holds unchanged, and the role's prompt resolves by digest in the
  same revision.
- *Selected* holds unchanged: by the lineup, or by the Section [4](#4-the-attention-model)
  alternate-agent card's recorded choice for the attempt, where a card surfaces
  the call's failure.
- *Proved* keeps the adapter half and drops the runner half, because there is
  no ward to conform. The call launch is a launch capability in the adapter's
  closed vocabulary, and the adapter build's conformance record must have
  proved it. The stage contract suite proves it per build against the real
  harness, as it proves every other launch capability: launched as the adapter
  launches it, the harness meets every clause of the call launch (Roles and
  Launch Shapes, above), with no tool built in, configured, or served.
  The store contract changes hands with the ward gone. A ward mount and the
  egress proxy enforce it for a stage. On the host neither exists, so the daemon
  keeps the enrollment's store to itself and hands the call only the current
  generation's credential, and the call launch proof is what shows the harness
  neither refreshes that credential nor reaches an update or telemetry host.
  A call placed on an extra host changes none of this (revision 155): the
  credential travels with the call, no host holds the store, and the host's
  own eligibility, its current proof included, is a placement condition
  beside the adapter's proof, never a part of it (Roles and Launch Shapes).
  No call runs on an adapter
  build whose record lacks the call launch, and a deterministic fake or a
  budget never stands in for it, since they cover output handling and not what
  the harness can do. A hand audit is not a proof. The one exception is
  interim: the single Claude call driver that exists today keeps running on its
  hand audit, for the harness build that audit covered and no other, until its
  adapter carries the record. No second call driver joins on a hand audit
  (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)).
- *Credentialed* holds unchanged. A judgment role's selection names an
  enrollment like any other selection, the generation rules apply, and the
  call draws on that identity's budget and usage pool, though it holds no
  execution slot on the pool (revision 72). The judgment calls'
  borrowed review credential is the interim flag path and ends at the cutover
  below.
- *Snapshot* holds, with the call record in the place of `ExecutionAdmission`
  (the record paragraph below).

No Antigravity enrollment serves this class: a tool-free call would use that
harness as a raw inference backend, which its terms forbid (Antigravity: A Sign-In the CLI Holds).

A call has no gate before first use either, and the plan does not pretend the
audit is one; the two admission classes agree (revisions 65 and 97,
[`docs/history/decisions.md`](history/decisions.md)). What bounds a bad new selection or prompt is what
bounds any answer: the site's authority contract, its ceilings, and its
fail-safe. Where a site
carries a sampled audit (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)), that audit is the operator's look
after the fact. An operator
who wants the look before the answers count runs the new line as a shadow first
(Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)).

An upgrade can add a role
that the deployed lineup does not list yet, and the change that adds a role
names the lineup line to add. Until the line exists, a wardless role does not
run: each of its sites returns its declared fail-safe, and the daemon raises a
`system_health` item naming the role and the missing line, never only a log
entry. A wardless role whose admission fails at any step behaves the same way.
The drift auditor's item is `blocking` and holds unattended admission, because
that role's fail-safe carries the run on as if the audit were switched off and
nothing else surfaces the standing fault. Every other wardless role's item is
`advisory`: its fail-safe already hands the work to a human or a conservative
default, or the role only ever advises. One item stays open per such role and
resolves when the role is next admitted. A role the deployment leaves off, as
the publication author is with no prompt configured, is not missing a line
and raises no item. A ward role with
no line blocks its stage and raises an AttentionItem, because a stage has no fail-safe to return.
The researcher is the one ward role with a fail-safe (revision 76), so it
follows the wardless rule: a missing line or a failed admission returns its
failed request and raises the `system_health` item.

Every run records what was requested (selection and prompt, each by name and bound
digest, one provenance entry per role), what was admitted (the step 5
snapshot), and what was observed (effective model and serving operator with
provenance, usage redacted and sourced, auxiliary inference, routing). Observed
facts never authorise a future selection; they are authoritative history. A
versioned **treatment digest** groups runs for comparison (Section [8](#8-observability-and-optimization-telemetry)). It
covers only what should change behaviour; what it covers and excludes is
`canonicalTreatment` in
[`daemon/internal/domain/agent.go`](../daemon/internal/domain/agent.go). The selection digest stays the audit
key. The treatment digest leaves out the prompt, so the prompt digest is its
own comparison key beside it.

Every judgment call records the same three layers at call grain: its role and
site; the selection digest, prompt digest, treatment digest, and site-contract
digest; the lineup
revision and the enrollment generation it used; what was observed (effective
model, serving operator, and usage, as a run records them); the call it
shadows, if any; and the Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) input digests it already records. A call's treatment
digest is computed like a run's, with the call launch's digest in the launch
position. That digest is one per proved call launch version and the same at
every site, so the site stays a separate key and two selections compare at one
site on equal terms. The site-contract digest covers the site's fixed
instruction and its output contract
([`daemon/internal/inference/contract.go`](../daemon/internal/inference/contract.go)).
Comparison is paired, not randomized: a shadow and the
call it shadows share one input digest, and a workspace role is compared
before and after a lineup change by treatment and prompt digest.

Review independence (Section [7](#7-review-policy)) is a recorded fact, never an admission gate
(owner decision, revision 65); that section holds the rule and names the
judging and writing roles whose pairing is recorded. The record derives each
selection's lineage group from its enrollment's client kind and its model id. A
group is derived per vendor family and curated conservatively; the same weights
through any route are one group; unknown lineage is recorded as unknown.
The earlier lineage gate this replaced is in
[`docs/history/decisions.md`](history/decisions.md) (revision 65).

The `ProviderProfile` of revision 36 is superseded. Its approval role moved to
the tree (revision 39), now its adapter pins, routes, and model list
(revision 111), and its remaining facts, `enabled` and
`cost_owner`, are identity fields. `freesided auth` keeps the profile name for
the operator.

The cutover has two steps because the daemon never writes the control-plane
tree. The first step lands the schemas, dual-read, and enrollment adoption while
the interim flag selection stays active. The second step is the operator's:
`freesided auth adopt` adopts each interim identity's store as an enrollment
with an initial generation and emits a proposed baseline patch (the baseline
agents and the deployment lineup, carrying resolved enrollment ids). A human
commits it. Selection activates and queued inputs are rewritten to agent
digests. The baseline lineup lists every role that policy
asks work from by role name, judgment roles included, and never a stage name,
so the first real lineup needs no key migration. The flags, the judgment and
review flags among them, are removed once every such role admits
([`daemon/README.md`, Select Agents Through The
Lineup](../daemon/README.md#select-agents-through-the-lineup)).

The baseline was honest: adoption gave each writer role the exact Claude
model and effort its launch passes, so no baseline agent sat on
`claude-code-native-default`, the offer that left the model to the CLI.
Making the writers explicit was a change, not migration (#1616). A selection
always names its model, so that state cannot recur. The move from agent
documents to selections is its own cutover, add then migrate then remove
(#2596, #2597, #2599), under the rule that a record of a past selection is
never upgraded through current configuration: a record admitted under an
agent digest keeps it and is never re-resolved as a selection.

The cutover rules of revision 36 carry forward unchanged. A nonterminal run or
admission that carries an `auth_identity_id` but no agent digest is read under a
permanent legacy rule: it keeps its admitted identity and credential mode and is
never resolved against a current agent. An interim identity that cannot be
adopted is retired; its nonterminal runs are cancelled through the Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)
contract with an AttentionItem naming it, and its requests and policies stay
unbound until the operator remaps them. Agent-only selection activates only
after every such run has closed. A binding the cutover cannot classify, rewrite,
or retire fails closed.

This section fixes the principle, the objects, the cardinalities, and the
admission steps. The field-level schema, the canonical encodings, the adapter
capability vocabulary, and the lifecycle command set are settled by the
admitted-agent contract unit, the enrollment unit (#867), and the selection
units of revision 111 (#2596), not listed here.
Deliberately not built:

- A qualification ledger with projections and supersession (one proof
  suffices, the adapter suite per build; a stage is bounded by its output
  validation and the ward's gates, a call by its site's authority contract).
- Alias and withdrawal machinery (the discovered catalog under the tree's
  model list is the active set, and git and the admission records are its
  history).
- Stored projections beyond the treatment digest.
- Percentage and cohort experiment arms. At one operator's volume, a few dozen
  tasks a week, a random split cannot separate two options, and a paired
  comparison on identical input can. Revisit if a role reaches hundreds of runs
  a month or a second operator joins.
- One runtime for every role, fallback from one role's lineup line to
  another's, and per-model or per-harness prompt overlays (each rejected above).
- Independence gates or named independence policies. The pairing is a recorded
  fact (Section [7](#7-review-policy)).
- Enforcement of auxiliary inference where the baseline cannot honour it.
- A separate credential-pass record (it is a proved adapter capability).

#### Multi-Subscription per Provider

Two identities of one provider (a work
and a personal subscription), each with its own enrollments, are
a supported shape. Selection among them is a lineup line, a task line, or a
carded per-attempt choice, never silent: no default is inferred from enrollment
order, recency, or availability. Cost owner is read from the selected
enrollment's identity on every selection and recorded with it, so one project can
attribute a review to one subscription and an implementation to another.
Parallelism limits count per usage pool, not per identity, so two identities
on one pool share its limit, and two pools of one provider add their limits
(revision 72).
The operator owns compliance with each provider's terms for multi-account
use; Freeside attributes usage to a named identity and neither endorses nor
polices the arrangement (Section [14](#14-risks), subscription-terms drift).
Antigravity is the exception: one account per deployment (Antigravity: A
Sign-In the CLI Holds, below).

#### Antigravity: A Sign-In the CLI Holds

Google Antigravity's CLI is a third harness, run on the owner's personal plan
sign-in: a reviewer first (the reviewer phase), a writer later (the writer
phase), owner decisions of 2026-12-01 and 2026-12-02 (revision 146). Both are
this harness's phases, not the roadmap's. Google's terms forbid using the plan's credentials "directly
within third-party software, tools, or services outside the official
Antigravity runtime", and permit running the unmodified harness through its
supported interfaces. So Freeside never handles this credential, and the
store contract above, written for credentials the daemon holds, doesn't fit
it. This subsection states what holds instead. The terms basis is Google's
Antigravity Additional Terms and its FAQ as read on 2026-12-02; the terms
page carries no date. The facts it rests on were measured on one CLI build
and one `container` build, which the
[spike report](spikes/antigravity-harness.md) names, and the flags, files,
and settings that implement them are in the
[spike note](../devlog/2026-12-02-1100-antigravity-spike.md). Like every
pinned-CLI empirical contract, they are re-proved on every version bump, and
a build that differs reopens the fact it changes, not this design.

**The invariant: the daemon never reads, refreshes, copies, stages, or
substitutes an Antigravity credential.** The unmodified, pinned CLI signs in
and renews its own sign-in. Freeside reaches the harness only through its
supported interfaces: headless use (`-p`, and the CLI's own non-interactive
commands such as its model list and usage read) and the Agent Client
Protocol (ACP). It never uses an internal API, a patched binary, or a
token-bearing request of its own. The route rule: a launch that ends in a
structured answer uses `-p`; an open-ended writer run uses ACP.

**The store.** The CLI keeps its sign-in in its own home, on a volume
Freeside owns, never the owner's. Every run mounts that home read-only. The
CLI renews an expired access token in memory, through Google's sign-in host,
which the run's egress allowlist admits for that reason, and the stored file
stays as it was. Only the owner's sign-in mounts the home writable, in a
guest that holds it alone, and the owner gives the authorization code to the
CLI there, never through the daemon; no sign-in starts while a run holds the home, and
no run starts while a sign-in holds it. The daemon enforces that exclusion
itself: `container` refused a second writable guest, but whether it refuses a
writable guest beside read-only ones was not measured. The CLI's full-screen interface never
runs on the home, because it can write the CLI's workspace-trust list there,
and one broad entry would trust every later run's workspace. The live view
of a running reviewer (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
Writer Outcome Authority) reads the reviewer's own output in a run that
mounts the home, and the daemon never opens the home or the sign-in itself.
A reviewer, root in its own container, could swap a program the read runs,
link a directory above its output to the home, or swap its output for a
link to the sign-in after the read's link check, so the read returns the
sign-in, but only as the reviewer could already print it into its own output
(revision 161). So the invariant holds: the daemon never chooses to read the
credential. A sign-in the reviewer prints into its output (or returns through
that read) is untrusted agent output, in the view as in the output kept
after the run.

**A home per host** (revision 155; held, Where it runs, below). The home is a
host's own. To run Antigravity on an extra host, the owner signs in at that
host's console, as fleet setup, into a home Freeside owns there, never the
owner's, the way the owner already signs in by hand on each host for T3
Code, another agent tool the fleet runs (owner decisions of 2026-12-09). The invariant holds on every host: the daemon never
reads, refreshes, copies, stages, or substitutes a sign-in, so it never
carries one from host to host, and a host's home is written only by a sign-in
made on that host. Every run on a host gets that host's home read-only, and a
sign-in and a run exclude each other per host: no sign-in starts on a host
while a run there holds its home, and no run starts there while a sign-in
holds it. Today's records can't say that yet: a generation is appended at
each sign-in, the standing approval ends when the owner signs in again, and
one identity lease keeps a sign-in apart from every run (below). Read as
written, a sign-in on one host would stop or supersede the runs on every
other. So how an enrollment's generations, its standing approval, and its
lease record a sign-in per host is open, and the per-host sign-in's unit
settles it, in a plan revision if those rules change, before an Antigravity
launch runs on an extra host. The same unit settles which host's home the
usage reading and the sign-in check's model list are taken on (Usage and
Approval, below), which today assume the one home.

**What doesn't apply, and what stands in its place.** An Antigravity
enrollment keeps the records of Admitted Agents: an identity, an enrollment,
its generations, and a usage pool. These clauses of today's contract don't
apply to it:

- *The daemon-authored volume* (credential delivery, above). The owner signs
  in through the CLI's own flow, and no daemon transaction writes or
  replaces the credential.
- *Store mutation under the lease, beyond the sign-in* (concurrency item 1,
  above). No run and no daemon operation writes the home. The sign-in is the
  one mutation, and the identity's lease keeps it apart from every run, as it
  does any mutation elsewhere.
- *The account binding read from the credential* (Admitted Agents). No
  supported interface names the account; only the plan tier is visible. The
  operator names the account at enrollment, revision 36's rule holds on that
  statement, and one account per deployment is a count of enrollments.
- *Generations with a manifest digest and expiry.* A generation is appended
  at each sign-in and carries the operator's account binding, with no store
  manifest digest and no expiry, because the CLI rewrites what it stores and
  the daemon never reads it.
- *Admission step 3's store contract.* The conformance record proves instead
  that the home reaches the run read-only, that the CLI's in-memory renewal
  is the only credential change, and that update and telemetry hosts are
  absent from the allowlist. The sign-in host is reachable by the run, since
  the CLI renews there.
- *Step 4's refresh before launch.* Expiry isn't observable to the daemon,
  so step 4's other branch applies: no refresh exists, and an authentication
  failure at use fails the attempt closed and raises the revoked-identity
  marker.
- *Step 5's manifest digest.* The snapshot records the generation and no
  digest.
- *The account probe* (Observation, Never Authority, below). It may record
  the plan tier and the CLI version. The masked label is the operator's
  name for the account, never a provider value.
- *The credential-integrity probe.* A sign-in check stands in its place: the
  CLI's own answer to a call that needs a sign-in, which reads no
  credential.

**One account.** A deployment holds at most one Antigravity account: one
identity, with no pool of accounts, no rotation, and no routing across
Antigravity accounts. That is the owner's reading of the terms' ban on
"sharing, pooling, or reselling individual entitlements across multiple
users", stricter than its text. The one account may be signed in on every
host, as T3 Code's is (owner decision of 2026-12-09; revision 155). It stays
one identity, with no pool and no routing across accounts: a host's sign-in
is meant to decide only whether that host can take an Antigravity launch,
never which account runs it. Nothing checks that. No supported interface
names the account (above), so the owner states the account at each host's
sign-in as at enrollment, and a host signed in to another account would
turn placement into routing across accounts with nothing to show it
(Section [14](#14-risks)).

**A reviewed repository's configuration never runs or governs its run.** The
CLI loads a workspace's rules, skills, agents, plugins, MCP servers, and
executable hooks from several roots and from each ancestor directory. Its
hooks and MCP servers ran as root, outside its terminal sandbox, in every
launch mode, beside the sign-in, and no flag or setting stops them. So the
working tree an Antigravity launch sees carries none of the CLI's
configuration files. Git history keeps them, so a change to them is still
reviewable, and the gauntlet still detects it as an advisory (Section
[5.8](#58-control-plane-trust)). Detection alone isn't enough here: a hook
would run before anyone read the finding. Model commands run in the CLI's
terminal sandbox, which saw a read-only home and a scrubbed environment;
whether one can open the CLI's memory is unproved (Section [14](#14-risks)).

**Concurrency.** Runs share the one sign-in, each mounting the home
read-only; two at once were measured, and the usage pool's parallelism limit
bounds how many run. A writable mount, which only a sign-in takes, runs alone.
So no run writes the store the others read. With a home per host, the runs on
a host share that host's sign-in, and the pool's limit bounds the runs on
every host together.

**Spend.** No Antigravity run spends purchased credits. The home's settings
keep credit spending off, a launch refuses when they say otherwise, and
nothing in a repository a run reads can change that: a repository's own
settings don't apply to it, and the home is read-only to every run.

**Data use: two separate rules.** *Telemetry:* the owner keeps it off on the
account and checks it at each sign-in, because nothing reads it back; the
ward never admits the telemetry host, and an ACP launch tells the CLI not to
send it. *Content:* Google's employees and contractors may read what a run
sends, "Even when your Telemetry is toggled off" (the terms' data item). So
a private repository's content reaches an Antigravity run only for a project
whose owner chose that; without the choice, no Antigravity selection runs on
the project. Fixture and public repository content need no choice.

**Approval.** Every real sign-in waits for the owner's explicit approval
(owner decision, 2026-12-01). Each enrollment then carries one standing
approval, which the owner gives when signing in and enrolling. It names each
kind of call the daemon may make without a person: in the reviewer phase,
a review, a model list, a usage reading, and a proof launch. The daemon makes
no Antigravity call the approval doesn't name, and checks it at each launch.
The approval ends when the owner withdraws it or signs in again. The sign-in
check is the model list, and the plan tier is read at sign-in, with the owner
present; the account probe records that value and makes no call of its
own. This is the shape Claude
and Codex enrollments have, where enrolling is the approval (Admission,
above). A spike or exit proof that uses the plan outside the standing
approval keeps approval per sign-in and per listed use.

**Models.** An Antigravity run uses Google models only, in both phases. Both
routes list other vendors' models, and choosing one would put the owner
under that vendor's terms while adding nothing over Freeside's own Claude
reviewer. So discovery keeps only Google's models, a limit beside the tree's
allow or deny list.

**Provider-side tools.** An Antigravity review can reach web search and
subagents: on the measured build no flag, setting, or permission turns them
off. Their results come from Google's side, not through the ward proxy. The
owner accepted this for a reviewer on 2026-12-02, so an Antigravity review
can't meet review's `forbidden` auxiliary-inference policy (The Stage Owns
the Launch), and for this harness #1659's question is settled: provider-side
search stays.

**Roles.** The reviewer phase runs the reviewer and the shadow reviewer,
which share the review launch. The writer phase runs the writer (below). These stay off Antigravity:

- *Judgment calls.* A tool-free call would use the harness as a raw
  inference backend, which the terms forbid. No wardless role's line names
  an Antigravity enrollment, and none serves the wardless admission class.
- *Specification runs.* They stay on Claude until the writer phase proves the writer
  path.
- *The researcher.* Its one tool is web search, which this harness can't
  keep inside the ward, and the owner's decisions don't name it.
- *Review steering.* The owner left it out; `-p` takes no mid-turn input.

**Where it runs.** Today, only in a ward on the daemon's host, where the home
volume lives. The cordon is unproved for this harness: Google's install page
puts the macOS sign-in in the keychain, which the cordon denies, and whether
the CLI then falls back to a file in a Freeside-owned home needs a macOS
sign-in. #4394 measures that, and whether a command a run starts can read the
sign-in. So no Antigravity launch runs cordoned, uncordoned, or in a ward on
another host. Antigravity therefore serves only ward mode until a cordoned
launch passes conformance (Admission, step 3; revision 150); in a
cordoned-mode project, selecting an Antigravity reviewer is refused under a
visible hold rather than moved to a ward.

**What lifts that** (revision 155). No placement rule keeps this harness off
a host: once #4394 reports and a cordoned launch passes conformance,
Antigravity runs cordoned on any eligible host that holds a current sign-in
(Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
Execution Hosts, Host states). Those two lift the hold wherever this plan
names it. Two more things are settled first, each by its unit: for any
cordoned launch, the telemetry and update hosts (below), and for a launch
on an extra host, the per-host records (A home per host, above). That
record must show under the cordon: the
home read-only to the run, the reviewed repository's configuration files
absent, and no command a run starts able to read the stored sign-in.
Whether a command can open the CLI's memory stays unproved there, as it is
in the ward (Section [14](#14-risks)). If the spike finds that a run's commands can read the
sign-in and no rule denies it, Antigravity stays in a ward on the daemon's
host until a rule does. One thing the ward gives has no cordoned equivalent
while the network is open (`host_open`): its allowlist keeps the telemetry
and update hosts away. How a cordoned launch answers that is its unit's to
settle before it runs.

**Shared points.** Both routes depend on the one sign-in, the one home, the
one pinned binary, the one quota, the account's telemetry setting, and the
account's standing with Google. A failure of any of them stops both routes,
and the daemon reads it that way: it never retries one route's failure of a
shared point on the other. With a home per host, the sign-in and the home are
a host's own, so a failure of either stops both routes on that host alone;
the binary, the quota, the telemetry setting, and the account's standing stay
shared by every host.

**Usage.** A usage reading is the CLI's own usage read over the headless
route, an account call that spends no tokens, taken on the read-only home.
It never goes over ACP, where the same words reach the model. Whether that
read renews an expired sign-in is unmeasured; on a read-only home any renewal
stays in memory. *A ceiling, proposed for the owner to accept or drop in
review:* an Antigravity window counts as exhausted once its remaining share
falls to 10%, or another floor the owner picks. It reuses the exhausted
mark (routing policy, above) and adds no new reader of a reading, so it binds
only where that mark binds: the router passes over the window and the quota
park times a parked attempt by it, while a line that names the enrollment
still admits, and Google's own refusal stays the backstop.

**The writer, as planned.** The writer runs over ACP, which carries
mid-turn steering, a live answer to each permission request, typed tool and
diff events, and a switch that stops telemetry. The daemon answers every
permission request; a prompt sent mid-turn replaces the turn, so steering is
a new turn, not an addition; and the same removal of the CLI's configuration
files applies to the writer's tree. Two things are open, and the writer's
units settle them before it runs: whether a configuration file the writer
creates mid-run takes effect, which is unmeasured, and how the candidate keeps
the repository's own copies of the removed files. It starts after the reviewer phase's exit proof passes and the owner
says go (Section [11](#11-roadmap-build-order-and-coordination), Phase 2).
The owner then names the writer's call kinds on the enrollment's standing
approval, which needs no further plan revision.

#### Observation, Never Authority

A credential-bounded account probe may record,
per identity:

- A stable account fingerprint.
- A masked label for operator display only, never written to evidence,
  composition manifests, run records, or export.
- Auth type.
- Plan type.
- Expiry and, where independently observable, revocation state.
- CLI version.
- A model and capability snapshot.
- The last probe time.
- The last execution time.

Probe output feeds only `system_health` items, proposals, and the
operator-facing identity projection (`freesided auth list` and the clients'
display, which show the masked label). Every probe-derived item carries the
`advisory` posture, so an observed expiry, revocation, or plan change informs
the operator without closing the unattended admission gate; the operator's
explicit stop action and the existing credential-integrity and revoked-identity
markers keep their own postures. An Antigravity probe records only the plan
tier and the CLI version, and the account's label is the operator's (Antigravity: A Sign-In the CLI Holds).

The gate is an exclusion list: no probe value is read by preflight, by
scheduling, by the `max_parallel_executions` limit, or by any driver. Those
consumers read only the operator's explicit identity, usage pool, and
enrollment records, the tree, and the resolved policy. A probe that observes a lapsed
plan or spare capacity produces a card or a proposal, never a changed
selection. The discovered catalog is not probe output under this gate: it is
the harness's own report of what it can run, and it has two readers.
Admission reads it to check that a selection someone made names a model and
effort the harness reports, and the router reads it to drop an enrollment
that cannot serve a role's lineup model from that role's candidates. Neither
is authority: the catalog, under the tree's list, bounds what may be chosen,
and only an operator's line, card choice, or ordered routing policy chooses.
A newer model it reports becomes selectable, never selected.

**Codex account facts come from the snapshot (revision 80).** They are
advisory claims decoded from the stored ID token, never reported fresher than
that token. They require a verified match between the decoded account ID and
the identity or generation's fixed account binding; missing, unverifiable, or
mismatched bindings leave those facts unknown without altering admission,
credentials, or enrollment. The access token supplies its own expiry; the ID
token's expiry is not a substitute. This path cannot detect a revocation or
plan change since those claims were issued and must not report either as
freshly checked. How they are decoded and dated:
[ADR 0004](decisions/0004-read-codex-account-facts-locally.md) and the
[Codex observation note](../devlog/2026-10-05-1145-codex-observation-boundary.md).

What a network probe can report remains a pinned-CLI empirical contract.
Under Freeside's setup-token credential, the pinned Claude CLI offers a token
digest plus an auth check, and the Claude usage spike settled what it shows
about usage ([spike note](../devlog/2026-11-03-1457-claude-usage-share-spike.md)).
The weekly windows are the only ones with a used share, and that share comes
only from the rate-limit headers of an inference turn, so a reading is as
fresh as the last turn and there is no idle read. The five-hour window shows
status and reset only when a turn's rate-limit event names it and is
otherwise `unsupported`. Model-scoped windows are `unsupported`, except the
Fable weekly bucket: a Fable turn's headers carry it, it reads as a share like
the weekly window, and it limits only Fable models
([note](../devlog/2026-11-10-1830-claude-fable-window.md)). Account
facts are a separate matter: the setup token lacks the `user:profile` scope,
the provider refuses the profile and usage requests, and the Claude probe's
proven floor for account facts such as plan type stays integrity plus
authentication.

**Usage observation (revision 77).** A usage observation records what a
provider reports about a subscription allowance. It is one record per usage
pool carrying the plan where known. A pool names exactly one of its
enrollments as its collector: only that enrollment collects for the pool,
and the pool's window readings come from it alone. The collector
defaults to the pool's first enrollment and changes only by an explicit
operator reassignment. Collection never fails over on its own: a collector
whose answer is unsupported or whose refreshes fail shows that status, with
readings kept or absent under the stale and failed rules of Section [10](#10-operations-and-onboarding),
and never switches to another enrollment silently (the no-silent-fallback
rule of Section [4](#4-the-attention-model)). The record holds one reading
per provider window, each with its own observation time. A pool whose
collector reports unsupported, or whose refreshes never got an answer, holds
the statuses and no window readings, never a synthetic window. The record's
fields, including each enrollment's availability answer:
[`daemon/internal/domain/pool_usage_observation.go`](../daemon/internal/domain/pool_usage_observation.go);
the commands:
[`daemon/README.md`, Refresh A Usage Pool's Usage Record](../daemon/README.md#refresh-a-usage-pools-usage-record)
and [Change A Usage Pool's Collector](../daemon/README.md#change-a-usage-pools-collector). The record
attaches to the usage pool, not the identity, because the
provider meters the pool: two enrollments on one subscription observe one
allowance, and no display may add them up or show a pooled share across
pools of different size. Five readings stay distinct and never share a
"remaining" or "reset" field: a credential's expiry (when authentication may
stop working, an enrollment-generation fact), a usage reset (when one window
renews), a billing renewal (a subscription event, where the provider exposes
one), a reset credit (a provider-issued action that can restore allowance,
shown to the operator and never redeemed by Freeside on its own), and run
consumption (what one invocation drew, Section [8](#8-observability-and-optimization-telemetry)). Unknown stays unknown.
Collection and refresh are operations (Section [10](#10-operations-and-onboarding)); delivery to the clients
follows Section [5.14](#514-client-synchronization-and-conversations). An
Antigravity reading is the CLI's own usage read on the read-only home, and
the proposed ceiling marks a window exhausted at a floor on its remaining
share (Antigravity: A Sign-In the CLI Holds).

A usage observation is observation under this subsection's exclusion list.
Above admission, a reading picks a pool only through the router's recorded
first-admission choice (routing policy, above), so every selection a reading
influenced is a recorded fact that names the readings, never a silent switch.
The quota park (Section [4](#4-the-attention-model)) uses readings only to
decide when a parked attempt starts on the line it already has; it never
picks a selection, credential, or pool. What it reads:
[`daemon/internal/engine/quota_park.go`](../daemon/internal/engine/quota_park.go). An observation also informs the account
usage view and the facts shown beside the selection choices in the clients, it
may inform a proposal, and from revision 99 it may mark a pool's window
exhausted. The operator's recorded
lineup line or task line is still what admits a selection and so its credential,
and admission never reads a reading. A task line the operator set by
hand admits whatever its pool's reading shows; when the provider then
refuses the run, that attempt fails as a provider quota failure and the task
parks on its line until the window resets (Section [4](#4-the-attention-model); revision 103),
with the latest reading shown beside the hold. The router never moves it;
the alternate-agent retry card offers the move, with the same reading beside
it, when the operator opens it or when no reset time is known.

### 5.5 The CI Trust Boundary

An agent branch can modify scripts that a privileged GitHub Actions job later
runs. Same-repository PRs do not get the protections of fork PRs. A job's
implicit `GITHUB_TOKEN` and OIDC identity are authority even when the YAML
names no secret.

Every onboarded repository therefore has an **automation trust profile**:

```yaml
repository_security:
  pr_execution: audited_same_repo | fork_untrusted | local_only
  candidate_automation_changes: block | advisory
                                             # .github/workflows/**,
                                             # .github/actions/**, action.y*ml,
                                             # CI entrypoints. block, the
                                             # default: publish-blocking in
                                             # the ordinary workflow; routed
                                             # through control-plane change.
                                             # advisory: publishes with the
                                             # finding surfaced (below)
  pr_github_token_permissions: read_only
  allow_oidc: false
  allow_environment_secrets: false
  allow_secret_bearing_pr_jobs: false
  allow_self_hosted_ci: false
  allow_pull_request_target: false
  allow_reusable_workflows: false
  allow_package_publishing: false
  allow_artifact_consumers: false
  allow_issue_comment_workflows: false       # workflows triggered by
                                             # issue_comment; gates only the
                                             # specification comment
                                             # (Section 5.11) and the
                                             # issue_comment effect kind
                                             # (Section 5.13), never
                                             # publication
  allow_issue_workflows: false               # workflows triggered by issues;
                                             # gates only autonomous
                                             # follow-up filing (Section
                                             # 5.17), never publication
  commit_plan: single_commit | plan_preferred
                                             # Section 5.6 agent-proposed
                                             # commit plan; conservative
                                             # default single_commit.
                                             # preferred falls back to one
                                             # commit with a surfaced
                                             # notice when a non-empty
                                             # import has an absent plan or
                                             # an enumerated agent-caused
                                             # structural/non-secret
                                             # screening rejection
                                             # (zero-change imports keep the
                                             # empty commit and surface a
                                             # present plan as not honored);
                                             # under plan_preferred, a
                                             # decoded secret
                                             # anywhere in the plan's text
                                             # blocks instead (Section 3.1)
  message_ruleset: github/1
                                             # built-in versioned commit-
                                             # message screening ruleset
                                             # (Section 5.6); the
                                             # identifier is validated
                                             # against the built-in
                                             # registry at profile review,
                                             # digest-bound
  workflow_audit_digest: sha256:...
  review: {mode: freeside_invoked, config_digest: sha256:...}
                                             # Freeside-owned production
                                             # review stage (Section 7);
                                             # historical auto and
                                             # framework_triggered profiles
                                             # require owner re-approval
                                             # under the versioned digest;
                                             # native review is observation-
                                             # only evidence
  external_reviewers:                        # optional; empty by default.
    - {forge: github, account_id: 41, login: "codex[bot]", authority: drive_round}
                                             # the source-specific admission
                                             # of Section 5.19: an identity
                                             # outside the control plane
                                             # whose finding on a published
                                             # PR may start a review round.
                                             # Forge, immutable account ID,
                                             # and login must all match; an
                                             # unlisted identity's finding is
                                             # stored and drives nothing. An
                                             # empty list leaves the profile
                                             # digest unchanged
```

The audit attests the PR job's **effective authority**, including:

- effective `GITHUB_TOKEN` permissions;
- OIDC availability;
- environment and deployment credentials;
- reusable workflows and local composite actions;
- self-hosted runners;
- package-publishing permissions; and
- any workflow that consumes artifacts produced by untrusted PR code.

The audit also enumerates every workflow triggered by `issue_comment`. Those
workflows run from the default branch with the repository's secrets, and the
specification comment (Section [5.11](#511-github-integration-reconciliation-plus-intake)) would start them when it posts
and again each time the daemon edits it. While
`allow_issue_comment_workflows` is false, a repository that has one posts no
such comment and makes no such edit. Setting it true records that the reviewing human accepted the
listed workflows. The audited set records a digest for each listed workflow,
taken over the workflow file and the local reusable workflows and composite
actions it uses. Those digests are part of the digest-bound profile. The daemon
rechecks the enumerated set and its digests against the current default-branch
tip immediately before each create or edit, and drift refuses that call. Clearing drift
needs the owner's review of the profile under its new digest.
The key never affects pull-request publication. A profile
reviewed before revision 66 does not approve the comment operation until the
owner reviews it again under its new digest.

The audit likewise enumerates every workflow triggered by `issues`, which a
filed issue starts when it opens and when it is labeled or milestoned. While
`allow_issue_workflows` is false, follow-up issues file only on a person's
approval (Section [5.17](#517-follow-up-issue-filing)), whether or not the
repository has any `issues` workflow. The set follows the `issue_comment`
set's rules: setting the key true records that the reviewing human accepted
the listed workflows, each listed workflow carries a content digest in the
digest-bound profile, the daemon rechecks the set and its digests against
the default-branch tip immediately before each autonomous filing, and drift
refuses autonomy until the owner reviews the profile. "The issue-automation
audit" means both sets. An autonomous filing needs the `issues` set
accepted; a filing a person approves on the card does not, as today. A
comment needs the `issue_comment` set accepted on either path. Accepting an
empty observed set still requires the key: a profile without the key
approves neither an autonomous filing nor a comment even when no workflow is
observed. A profile reviewed before revision 121 approves neither an
autonomous filing nor an `issue_comment` proposal until the owner reviews it
again under its new digest, because its `issue_comment` acceptance covered
only the specification comment.

**Automation-control changes may publish as advisory.** Under
`candidate_automation_changes: advisory`, a candidate change to an
automation-control path publishes. It lifts as an advisory finding, shown on
the ready card and in the PR-body section candidate prose cannot forge, as a
reviewer-instruction edit does (Section [5.8](#58-control-plane-trust)). It
never blocks and carries no waiver. Detection stays a mandatory minimum: a
profile can widen the automation-control patterns but never narrow them, and
`advisory` changes only what a match does. `block` is the default. The value
is part of the digest-bound profile, so only the owner sets it, at profile
review; no candidate or run can set it. What the owner accepts before merge:
the candidate's workflow runs in CI when the pull request opens, before
anyone reviews it. That job holds whatever GitHub gives a same-repository
pull-request job that the edited workflow asks for (a writable token, any
secret not behind a protected environment, an identity token), not what the
audit attested for the base's workflows. Where the repository's branch rules
let such a token merge, the job can merge its own pull request or another;
and with `pull-requests: write` it can rewrite the pull request's body,
advisory section included, so the ready card is the advisory record the
daemon relies on. The
profile's limits describe pull-request jobs only, so the advisory for a
workflow change also lists each job the change adds or alters that runs on
any other trigger, with the token permissions it asks for and whether it
reads secrets or asks for an identity token. Not yet built: #3140 builds the
job list.

**A merge reviews the workflow change it carried.** Under an `advisory`
profile, merging a pull request that Freeside published is the review of the
workflow change it carried. The daemon accepts the default branch's workflow
files as the reviewed surface, with no profile review, only when all of
these hold:

- every difference between the workflow files last accepted and those on the
  default branch is a change that a Freeside-published pull request carried,
  that its advisory on the ready card showed, and that merged with the same
  content Freeside published;
- nothing else the audit records has changed: repository settings, runners,
  environments, and branch rules;
- the fresh audit stays inside every `allow_*` limit of the profile; and
- no workflow's token could have made the merge, so a person with merge
  rights made it. A candidate's CI job never accepts its own workflow
  change or another's.

Anything those conditions don't cover is drift, and drift still fails closed
until the owner reviews the profile. The daemon records the accepted surface
beside the profile, not in it: accepting a change leaves the profile and its
digest unchanged, so a run in flight keeps the profile it was bound to, and
drift is measured against the accepted surface.
Profile review still sets the starting surface and every limit, and the
specification comment's recheck above is unchanged. What the owner
accepts after merge: whoever may merge to the default branch can accept a
workflow change that only profile review could accept before; accepted
changes add up without a fresh review of the whole surface unless the owner
asks for one; and neither the audit nor the acceptance covers a script a
workflow runs or a remote action named by a mutable ref, the gaps Section
[5.11](#511-github-integration-reconciliation-plus-intake) names for
`issue_comment` workflows. Not yet built: #3140 builds the acceptance, and
until it lands every merged workflow change still needs a profile review,
except one to YAML comments alone.

**A YAML comment change isn't drift.** The audit records each workflow and
local action YAML file with its YAML comments removed and every other byte
kept, so a change to comments alone leaves the profile's digest unchanged
(revision 151). The audit uses that form only when its YAML parser confirms
the removal changes nothing else in the file; otherwise it records the raw
bytes, and any change drifts. A `#` inside a script or a quoted string is
content, not a comment, so changing it still drifts. The `issue_comment` and
`issues` workflow digests (Section
[5.11](#511-github-integration-reconciliation-plus-intake)) still cover every
byte, so a comment change to a workflow they list still pauses comments and
filings until the owner reviews the profile.

Phase 1A supports one repository with a machine-readable profile. A human
reviews it once; the daemon binds it by digest; drift fails closed, except
for a merged workflow change accepted as above. One daemon serves every
onboarded project, each with its own profile (Section
[10](#10-operations-and-onboarding), Environments; revision 125; built by
#3213, Stage 2 of tracker #3201).

Publication authenticates as a per-user agent principal under Section [10](#10-operations-and-onboarding)'s
GitHub App identity model. Every trusted registration is bound to that principal
by numeric App ID; App names and slugs are display metadata, never trust inputs.
Installation-token minting fails closed unless the target repository is
onboarded and trusted, and the specific installation is recorded as known for
that repository under a known registration bound to the principal. This holds
whether the registration uses the public default or the private work-account
posture.

Every worker-bound publication mint request supplies `repository_ids` containing
only the target repository's canonical numeric ID and narrows `permissions` to
the profile-approved operation. The response is untrusted until Freeside
verifies that it names exactly that repository, grants no permission beyond the
approved effective set, includes every permission the operation requires, and
has the expected bounded expiry. A missing or mismatched field discards the
token before any worker can receive it and fails closed. GitHub refuses a
push that changes a workflow file unless the token holds `workflows: write`,
so the publication set includes it under an `advisory` profile and never
under `block`. Only the daemon's publication path holds that token; no ward
and no agent-run process ever receives it.

The specification comment (Section [5.11](#511-github-integration-reconciliation-plus-intake)) mints its own narrowed
token: `issues: write` and `metadata: read` for the one target repository,
and nothing the publication set holds. GitHub's `issues: write` is wider than
the operation. It also labels, closes, locks, and creates issues, edits and
deletes any comment, and comments on pull requests, and a label can start
intake. So only the daemon's publisher holds the token. It reads the target
issue and lists its comments, creates the task's one comment, and reads and
edits only the comment whose ID it stored from that create's response. It
makes no other call, and only the publisher's own code keeps it from editing
any other comment. No ward and no agent-run process ever receives it.

**Standing prohibition:** no execution host, the daemon's or an extra one, is
ever a self-hosted Actions runner for a managed repository, because each run's
provider token passes through it (revision 137).

**A repository's CI is the independent check in cordoned mode.** In cordoned
mode, no clean room runs for any candidate: every candidate's own verification
is a set of cordoned checks on a host (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
Verification), so the project's CI and the owner's review are what check every
candidate independently (revisions 137 and 150). A project with no CI gets the
same host checks, and the publisher's Verification section on its pull request
says that no independent check ran (Section [5.15](#515-evidence-and-images)).

### 5.6 The Gauntlet: Workspace Handoff, Import, and Clean Verification

```
daemon-owned base repo ──exact base SHA──▶ agent workspace
agent exits ──▶ POST-AGENT WORKSPACE HANDOFF (the run's class's 5.7 gate):
   warded: credential-bearing execution context terminated; workspace
   mounted READ-ONLY in a fresh credential-free context
   cordoned: no process of the run alive; worktree read by the daemon's
   exporter outside the cordon
export helper emits content blobs + normalized change manifest + optional
commit plan + evidence manifest ──▶ gauntlet worker (unprivileged, out of
   process) validates
gauntlet ──▶ fresh daemon-owned checkout; daemon re-authors clean commits
fresh checkout ──▶ verification workspace (no credentials; trusted recipe
   runs checks and captures evidence; in cordoned mode, cordoned checks on a
   host as the run account with the host's network; in ward mode, clean and
   networkless in a ward or a slot)
verified candidate ──▶ required review pass (Section 7; pre-publication,
   adjudicated findings drive remediation and reverification)
reviewed candidate ──▶ git/publish ──▶ GitHub PR (under trust profile)
```

The handoff is the gate of the run's runner class (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), The First Ward
Gate): a warded run's VM handoff, or a cordoned run's, which exports only
after the run's host shows that no process of the run is alive (revision 134).
A cordoned run may run on an extra host, whose export crosses to the daemon's
host as untrusted input (revision 137). Everything from the export helper
onward is the same for both classes, except verification: in cordoned mode, no
clean room runs and every candidate is checked by cordoned checks on a host, an
adopted hand-back head included; in ward mode, verification runs in a clean
room (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
Verification; revisions 137 and 150).

Once ward authenticates a completed, released handoff, importing that output
cannot start or resume the provider. A daemon upgrade may change the backend
fingerprint without stranding this import: exact launch conformance still gates
new execution and running recovery. An import already begun continues to apply
current admission, trust, path, and attribution policy on every retry; its
durable import-start marker cannot be erased or bypassed by changing private
phase data. The released-output proof and the publisher's independent current
authority gates remain required.

Exactly two channels leave the agent workspace, and they never mix:

1. The **repo-change channel** carries content blobs, a normalized manifest,
   and an optional agent-proposed commit plan: how the validated changes
   group into commits, in what order, with what messages, carried as plain
   untrusted data whose schema only the importer interprets and validates,
   never as git objects. The channel permits regular files only. Symlinks,
   submodules, special files, and unusual modes are publish-blocking.
   Automation-control changes (Section [5.5](#55-the-ci-trust-boundary)) are
   publish-blocking unless the trust profile marks them advisory; then they
   publish as an advisory finding, as a
   reviewer-instruction change (Section [5.8](#58-control-plane-trust)) does.
2. The **evidence channel** carries typed, provenance-bearing artifacts under
   Section [5.15](#515-evidence-and-images). It is the only route by which a
   writer's transcript leaves the ward, or a cordoned run, to be kept.

The live view of a running writer or reviewer (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
Writer Outcome Authority) is neither channel. It is a display-only route out
of the running agent, under that section's conditions, that reads a
writer's transcript, which sits outside the workspace, or a reviewer's own
output, and it stores nothing it shows. Steering a running writer (same
section; revision 137) is neither channel either: it carries the operator's
message in, not output out.

The agent commits normally with git, but no trusted component ever reads or
imports anything from its `.git`: no objects, hooks, configuration, or history
as git state. What may cross is a **commit plan**: ordinary data the agent
writes at a reserved workspace path, proposing how the final validated change
set splits into commits. It crosses as a declared member of the handoff output,
so the ward's stray rule admits it and the ward's whole-output secret scan
covers it like every other exported byte, in every mode.

Under `plan_preferred`, the daemon derives the authoritative base-to-final
change set itself and accepts the plan only as an exact cover of it: every
derived change in exactly one ordered group, no unknown paths, every
interpolated intermediate tree structurally valid, and every resolved non-empty
group's publishing message screened. For a non-empty import, the daemon
re-authors one clean commit per resolved non-empty group when it accepts a plan,
or one daemon-authored commit under `single_commit` and in the enumerated
`plan_preferred` fallback cases below. A blocking failure authors no candidate.

Published tree content is confined by construction to the trusted base and the
validated final snapshot, so the tree-content publication surface equals the one
a single-commit import publishes; the screened messages are the one new
published surface. Intermediate commits are unattested ancestry, and evidence
and publication identities bind to the single candidate head (Section [5.15](#515-evidence-and-images)).
Agent commit SHAs, timestamps, and identities never cross.

Publishing messages cross as validated, labeled claim text, screened as
automation-control surface under the profile's `message_ruleset`. Under
`plan_preferred`, an empty remainder's non-publishing message skips those
screening checks after the plan-wide secret scan.

On a non-empty import under `plan_preferred`, the daemon falls back to the
single clean commit when the plan is absent, or when the plan is rejected for an
enumerated agent-caused structural or non-secret screening failure. The fallback
surfaces a notice naming the reason class. A zero-change import under
`plan_preferred` takes the deliberate empty-commit path after the tolerant scan
and surfaces a present plan as present-but-not-honored.

Under `plan_preferred` a decoded secret anywhere in the plan's text is
publish-blocking until remediated (Section [3.1](#31-autonomy-inside-the-ward), non-waivable). Under
`single_commit` a plan is not decoded or honored, its presence is surfaced as a
notice, and escaped credentials keep only the ward's literal best-effort
coverage.

Construction is blocked before either mode dispatches if the trusted base tracks
the reserved plan path or any descendant beneath it: the reserved name can be a
Git tree even though the plan channel itself is one regular file, and that
entire namespace is excluded from the derived change set. The walk exclusion and
the preflight use a path-component boundary; near-prefix names such as
`.freeside-commit-plan.json.bak` remain ordinary repository content.

The importer never trusts the workspace's `.git`, hooks, configuration, or
agent-written manifests. It enforces the exact base SHA, canonical paths,
allowlists, size limits, control-plane restrictions, and Section [5.4](#54-credential-modes-egress-profiles-and-concurrency) best-effort
secret scanning.

An addition may be excluded from the constructed candidate only when the
exact trusted base's `.gitignore` rules ignore it and the base tracks nothing
at or beneath its path. That covers a new regular file, in scope or not, a new
symlink, such as a build tool's link to its output directory, and a new nested
repository, such as a package manager's checkout. Tracked changes
keep their existing semantics. Candidate ignore rules, workspace Git state,
checkout-local excludes, and host Git configuration cannot authorize exclusion.
The full returned content still undergoes the existing integrity, structural,
secret, size, collision, and control-plane checks. A secret match, a
protected-path or collision finding, and the change set's total size still
apply to an excluded addition. Only the findings about content no commit will
hold drop: scope, a withheld or unscanned blob, a per-file size, and a symlink
or nested repository. No excluded content enters a constructed commit. The
rule applies to specification and publication imports alike; a handoff
requiring no repository changes keeps every addition and refuses it.

Permanent tests include malicious manifests, commit plans, blobs, and
evidence. Trusted verification recipes load only from approved control-plane
configuration or the trusted base commit. Freeside mechanically identifies,
risk-flags, and gates changes to verification-control files.

Named residual risk: in ward mode, candidate test code runs inside the warded
verifier or, for a Swift project's Apple-only modules, as a pooled uid in the
macOS verification executor (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), macOS Execution);
in cordoned mode, every candidate's checks run under the cordon as a host's run
account, which proves no clean room (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
Cordoned Verification; revisions 137 and 150), with the weaker promises Section
[14](#14-risks) lists.

### 5.7 The Ward: Runners, Handoff Gate, and Operating Modes

Runner backends declare capabilities; policy declares minimums. Freeside never
silently downgrades. Named capabilities are:

- `supports_detachable_workspace`;
- `supports_post_exit_export`;
- `supports_read_only_remount`;
- `supports_credential_volume_detach`;
- `supports_workspace_snapshot`;
- `supports_networkless_export`;
- `supports_enforced_provider_egress`: the proven writer-egress boundary. The
  agent workspace reaches only the declared provider authorities and, under
  `provider_registry`, the declared registry authorities through the daemon's
  CONNECT proxy on a host-only network. Live probes inside the writer refute DNS
  and direct connections. The realized proxy allowlist is conformance-checked
  against the requested profile, never trusted from configuration. This
  capability attests the enforcement mechanism, which is distinct from the
  *requested* egress profile (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)); and
- `supports_proxy_credential_injection`: the proven placeholder boundary of
  `subscription_injected` (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)), additive to
  `supports_enforced_provider_egress`, whose meaning does not change. Live
  probes prove that a placeholder launch reaches the declared provider
  authenticated as its identity; that the same placeholder is refused from a
  second run; that a request carrying credential shape other than the
  placeholder, or naming an undeclared path, is refused; that the identity's
  token is absent from the writer's filesystem, environment, inspect report,
  and export; that registry tunnels are unchanged; and that the run's CA key
  is absent after teardown. It belongs to the held mode (revision 103): it
  joins the provable set, and a credential-mode floor the contract unit adds
  makes it a minimum of every `subscription_injected` admission, only once a
  revision lifts the hold.

The cordoned class, `cordoned_host_process` (Cordoned Runs, below; revision
134), declares none of the capabilities above, and a ward declares none of its
own. Each of the cordon's capabilities proves one of its denials, and the
last proves how a run ends:

- `supports_cordoned_secret_denial`: a run can't read the owner's
  credentials or the login keychain, and can't read or write any instance's
  daemon state or the enrolled tokens;
- `supports_cordoned_launch_denial`: a run can't start anything outside the
  cordon: through launchd or Launch Services, as a launchd job that loads
  later, or in a Simulator device;
- `supports_cordoned_daemon_protection`: a run can't signal or attach to a
  process outside the run, or reach the program that starts runs on a host,
  and can't write anything the daemon, import, clean verification, or
  publication trusts, other than the owner's temporary directory and Clang
  module cache, which Xcode's tools share with every process on the account
  (Section [14](#14-risks)), or read or write another run's checkout or its
  CLI configuration and saved sessions, whether on the same task or another;
  and
- `supports_cordoned_run_end_proof`: the daemon finds every process a run
  started, ends any still alive, and shows that none remains before export.

A host proves them for itself, and a pass on one host admits nothing on
another (Execution Hosts, below; revision 137). An uncordoned run proves the
same capabilities less the part its project's setting lifts, under a proof
of its own, and is recorded as uncordoned. Where the program that starts runs
on a host holds the screen-recording and accessibility approvals, that host's
cordoned proof also shows that they don't reach a cordoned run (Cordoned
Runs). Every cordoned role (specifier, researcher, implementer, remediator,
reviewer, and shadow reviewer) and every cordoned check runs under the same
class and declares no runner class of its own (Cordoned Runs and Cordoned
Verification, below; revision 150). The network rule's capability would join
them if that rule lands, and it is held until extra hosts run (#3477; Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency)).

Operator input files, a task's attachments and those on user-authored
discussion messages, reach a writer only through a Ward-staged volume mounted
read-only outside the workspace, whose every file's bytes, path, owner, and
mode Ward proves before the writer starts; the agent's user can read them but
not write them, and agent- or daemon-authored attachments are never
delivered. A reviewer, routed or shadow, receives the task's attachments,
never discussion attachments: in ward mode through the same kind of proved
read-only volume, which Ward proves again before the reviewer starts, and in
cordoned mode staged outside its checkout, readable and not writable by the
run, under the same delivery rules. A cordoned run has no volume mounts: the
daemon stages its operator input files outside its checkout, readable and not
writable by the run, under those same delivery rules, a requirement each launch
meets and its proof checks (#3466; revision 150). On an
extra host the daemon sends them with the launch, and the host stages them
the same way (revision 137).

#### The First Ward Gate

The actual runtime must prove this sequence:

1. Write files in an agent workspace.
2. Terminate the credential-bearing execution context.
3. Mount the workspace read-only in a fresh, credential-free context.
4. Export it without exposing provider credentials, daemon state, or host
   credentials.

Candidate mechanisms include a detachable volume, a host-controlled block
image, snapshot/export, or a separate export VM.

The declared strong class for Apple container 1.1.0 is
`fresh_vm_read_only_volume_handoff`, conditional on the conformance checks
below; the name is the runner backend's declared identity.

The same-VM fallback (terminate the agent process, detach credentials, and
export from the same VM) is not merely weaker; running it on this runtime
refutes it. Release 1.1.0 exposes no host hot-detach, and a guest unmount is not
a credential-device detach: the credential block device stays attached and
remountable. Freeside must not implement or declare that class.

**The cordoned handoff** (revision 134, #3467, #3584). A
cordoned run has no VM to end and no volume to remount, so its class proves
its own sequence:

1. Write files in the run's worktree.
2. The agent exits, or the daemon ends it.
3. The run's host shows that no process of the run is alive, ending any the
   run left behind, because the agent's exit doesn't end its children. For a
   run with the Simulator setting it also shuts down and deletes the devices
   the run marked as its own and shows their processes gone, and it waits
   while any other device that wasn't running when the run started is running
   (Cordoned Runs).
4. The trusted exporter, run outside the cordon, by the daemon on its own
   host or by the program that starts runs on an extra host, reads the
   worktree as untrusted bytes and gives the importer the same manifests,
   under the same stray rule and whole-output secret scan, as a warded
   handoff. An export from an extra host crosses to the daemon's host, whose
   import treats it as hostile, as it does every export (Execution Hosts).

It is weaker than the ward's sequence. No VM boundary ends the run's processes
and nothing remounts the worktree read-only, so the proof rests on the daemon
finding every process the run started, across a daemon restart too (#3468). A
run the daemon can't show ended is never exported. Cordoned runs share the
account, so the exporter can't rely on the run's end alone. Cordoned run
directories live under one protected root the rule file denies, and each run's
rule file reopens only its own run directory, denying reads and writes to every
other run's directory, including runs of the same task and runs that start
later, and the exporter never follows a link out of the worktree it reads
(#3466, #3470; revision 150). Import and publication are the same in both
modes. A cordoned specifier's and researcher's outputs still cross to the
daemon only through the same gates that check them in ward mode (hostile import
and schema validation, never trusting workspace or configuration state), and a
cordoned reviewer's findings still cross through the same structured review
ingestion. Verification follows the mode: in cordoned mode no ward starts and
every candidate is verified by cordoned checks on a host, which is no clean
room; in ward mode candidates are verified in a clean room (Cordoned
Verification, below; revisions 137 and 150).

#### Writer Outcome Authority

Apple container 1.1.0 exposes no process exit status. The runtime models
only running and stopped, so at the inspection surface a stopped writer is
indistinguishable from a crashed one. The exit status's value is
agent-controlled under every delivery mechanism (an agent process chooses
its own exit code), so exit status is crash and refusal detection, never
adversarial proof. Acceptance authority stays with output verification and
the export gates. What the gate trusts is freshness and delivery: the
launcher's final act writes the CLI's exit status beside a per-invocation
nonce that ward journals before the writer starts, so a marker speaks for
exactly one invocation (the marker's shape:
`OutcomeMarkerPath` in [`ward/spec.go`](../daemon/internal/ward/spec.go)).

The write-once execution record is the canonical terminal authority for an
invocation: its export when it completed, its outcome when it failed, was
canceled, or was lost ([`domain/execution.go`](../daemon/internal/domain/execution.go)).
The ward journal is the crash bridge and cleanup authority, not a competing
execution result. After a restart, as in the live path, the driver
idempotently maps each closed journal outcome to the matching execution
record. The journal's fields and outcomes are stated in
[`ward/journal.go`](../daemon/internal/ward/journal.go).

`WriterComplete` is the successful release predicate. It holds when the
writer is stopped or proven absent, the marker is present with the
journalled nonce and status zero, and the live daemon observed the proxy
healthy throughout the writer's life. Only that live daemon may set the bit
after all four facts hold. Recovery never reconstructs the lost proxy-health
observation from a zero marker.

A daemon-commanded cancellation durably records its intent
(`CancellationRequested`) before ward issues stop, and that intent takes
precedence over the writer's own status. After proving quiescence, ward
completes teardown and closes `canceled`, and the driver records the
invocation canceled. Cancellation never makes the partial workspace a
publication candidate or a clean-verifier input. A graceful portable
handoff, which is not built yet, also needs a workspace capture: after
quiescence, [§5.10](#510-coherent-backup-encrypted-checkpoints)'s normalized
encrypted workspace capture completes, and its verified digest is durable
before cleanup can erase its source or ward closes `canceled`. Restore exposes
that capture only as untrusted input to a new attempt.

For an uncommanded stop, a matching nonzero marker is terminal failure. Ward
validates the nonce and status, persists the status (`WriterFailureStatus`)
before any cleanup can erase the marker-bearing workspace, completes
teardown, and closes `failed`. Source export is refused even when partial
edits exist. A declared failure transcript may be retained through the
existing sensitive-evidence mechanism after writer quiescence: the read-only
observer copies only the fixed, invocation-bound transcript, and it is
secret-scanned before it is kept. The journal records the retained digest or
an explicit unavailable disposition before cleanup. The copy's bounds and
provenance checks are in
[`ward/failure_evidence.go`](../daemon/internal/ward/failure_evidence.go).
The live view below reads a running writer's transcript earlier but
stores nothing it shows, so this copy stays the only retained one. Operational
capture failures leave the workspace and journal open for recovery. A
retained transcript supplies no source, verification, or publication
authority.

Recovery checks the durable amendments before it inspects marker state, in
this order: a recorded cancellation intent wins; then a recorded
`WriterFailureStatus` remains the failure classification while recovery
finishes teardown and closes `failed`, even when cleanup already erased the
marker. Marker classification runs only when neither amendment exists.

After a stopped or absence proof, a missing, malformed, or mismatched marker
classifies as loss; ward completes teardown before closing `loss`. A matching
zero marker permits recovery adoption only when `WriterComplete` was already
durable: recovery revalidates the surviving marker and absence facts but never
synthesizes the bit. Zero without that bit classifies as loss and follows the
same teardown-before-close order; nonzero closes `failed` even if a stale or
legacy completion bit exists.

If any required amendment, capture, teardown, or close fails, the journal stays
open for recovery to retry. The writer's transcript is evidence, never an
outcome signal: the pinned CLI's terminal stream event can report success
alongside an authentication error, and only the exit status tells them apart.
The live view below is no exception.

**Live view of a running writer or reviewer** (revisions 132, 152, and 161;
the writer's view built in #1926 on tracker #3461 for implementation writers,
remediations included, and in #4356 for specification writers, and its read
meets the "daemon pulls" condition below since #4414; the routed
reviewer's view built in #4398, and revision 161 records how its read meets
that condition in the reviewer paragraph below; the shadow reviewer's view
not built yet, #4429). The operator may watch a running stage's writer, and
a running reviewer, the routed reviewer or the shadow reviewer. This is the
one exception to reading a writer's or a reviewer's output only after it is
gone, and it holds only under these conditions:

- **Read-only.** The view has no write path into the running agent.
  Steering is a separate primitive (below), not a path through the view,
  and it is a writer's alone: nothing sends input to a running reviewer.
- **The daemon pulls.** The agent gains no new outbound channel and no
  egress. The pull is a fixed read of the daemon's own, at a place the
  daemon fixes, of fixed records only: a writer's transcript or a
  reviewer's own output files. For a writer, it runs nothing the agent can
  change, follows no path the agent chooses and no link, reaches no daemon
  state or host credential, never reads the credential the run holds, and
  treats what it reads as untrusted. The reviewer paragraph below states
  how a reviewer's read meets this condition.
- **Scanned before display.** Content is checked with the same credential
  rules as a retained transcript before it leaves the daemon, and the check
  runs as the stream grows, never only at the end. A match ends the view
  for that invocation, and clients drop what they hold of it. Content
  already displayed before a later match can't be taken back; for a
  writer, that match also withholds the whole retained transcript. The
  owner accepts that residual (Section [14](#14-risks)).
- **Grants nothing.** The view supplies no source, verification, export,
  publication, or outcome signal, and for a reviewer it is never a
  finding, a verdict, or evidence. A pull never delays or changes a
  writer's stop, quiescence, teardown, or outcome, or a reviewer's result,
  stop, or teardown. What it shows is never stored or kept as evidence; a
  writer's retained transcript still crosses only through the evidence
  channel after the writer is gone, and a reviewer's result is still read
  only after the reviewer ends.
- **Labeled unverified and inert.** Clients show the content as unverified
  agent output and render it inertly: it loads no image or preview, and a
  link shows as plain text that can't be opened.

A reviewer's run holds the review credential, and the reviewer may be able
to reach its own output, so the reviewer's view rests on the read itself
rather than on where the output sits. The daemon runs its own fixed read of
the reviewer's output, at the place it already reads that output once the
reviewer ends. The read runs as root inside the reviewer's own container,
where the reviewer also runs as root. It takes only a regular file and
checks for a link at the file itself, but the reviewer could replace a
program the read runs, link a directory above the file, or swap the file
after that check. Either way, the read
reaches nothing outside that container (so no daemon state or host
credential) and can return only what the reviewer could already print into
its own output, its credential or home included, and every byte still
passes the scan. So the read meets the "daemon pulls" condition and grants
the reviewer nothing (revision 161). That holds only while both the
reviewer and its read run inside the reviewer's own container, with the
reviewer as root and holding every privilege the read has; otherwise the
read must run nothing the reviewer can change and follow no link at any
path component. What the reviewer prints, its credential included, is
untrusted agent output. The view's scan screens it before display and ends
the view on a match, and a routed reviewer's output kept after the run is
screened by the same credential rules when a client reads it and withheld
whole on a match. The owner accepts the reviewer's residual (Section
[14](#14-risks)).

Discussion replies, and every other judgment call, are not covered and
stay unread while they run.

**Steering a running writer** (revision 137; not built yet, tracker
#3619). The operator may send a message to a running writer, and the message
is recorded in the writer's transcript. It is one primitive and doesn't
depend on hosts. The message is operator input, like a task's
text, never agent output or an outcome signal, and steering changes none of
the live view's conditions above. A cordoned launch is a one-shot run today,
so steering needs the CLI to take streamed input, a requirement on the unit
that builds it. ACP interactive attachment stays in Phase 3 (Section
[11](#11-roadmap-build-order-and-coordination)).

#### Golden Agent and Project Images

Golden images split into reusable agent bases, which carry a pinned vendor CLI,
and project images, which add one managed repository's verification
dependencies. A project image is still an agent image and must pass the same
ward gate.

The ward owns the realized launch shape; the contract is not the blanket absence
of every OCI metadata key. No agent base or project image may contribute or
inherit `ENV`, `WORKDIR`, `ENTRYPOINT`, `CMD`, `USER`, or `VOLUME` metadata that
changes the required shape. Apple `container` 1.1.0 merges image environment and
working-directory metadata into the created container and honors the other
launch metadata.

Before use, the image-side probe creates a container with a supplied command and
no environment or mounts, then requires exactly the fixed `PATH`, `/` as the
working directory, that supplied command, no mounts, no SSH forwarding, and no
publications. Ward repeats the runtime-exposed checks against the full daemon
specification before credentials enter or the container starts. The current
inspect report exposes no user field, so source and build validation must also
require the runtime-default root user for the root-owned workspace.

Inherited base metadata, such as the fixed `PATH` or a default `CMD` that the
daemon-supplied command replaces, is acceptable only when the probe proves
the required realized shape. A derived project image is checked again; a
compliant base does not make the extension trusted.

A reusable builder consumes the canonical repository identity, an exact
commit, and the trusted verification recipe. It derives a project image from
the approved agent base, bakes the toolchain its manifests select, the
dependency closure, and the tool configuration in as files, records the
repository, commit, recipe, base-image, and environment provenance, and
returns a digest-pinned image reference. Per-project image definitions and
copied dependency manifests do not live in the Freeside control-plane source,
so a changed dependency manifest rebuilds the runtime artifact without a
Freeside source change.

**A project may have no project image** (revisions 137, 150, and 160, tracker
#3619; built in #3621 and #3627, served alongside other no-image and image
projects in #4612, absorbing #3825). A project in cordoned mode needs no
project image, and Python, bash, Rust, and Elixir projects have no builder
path. A daemon may serve multiple no-image projects alongside image projects,
refusing only to serve one repository both with and without a project image at
the same time. A project with no project image is never in ward mode: ward mode
and a per-task ward-mode setting are refused for it. Its recipe is read from
the daemon-observed default-branch commit that anchors each cycle (Section
[5.8](#58-control-plane-trust); revision 160), and bound by its own digest
wherever a proof names the recipe, since no image carries it. Image upkeep
doesn't apply to it, and every candidate of it gets cordoned checks (Cordoned
Verification, below). Freeside's own agent and exporter images stay on the
daemon's host, and an extra host needs no container runtime (Execution Hosts,
below).

**Toolchains (revision 92).** The builder supports two toolchains, selected by
the manifests at the repository root or in one module directory the project
image names. Node, keyed by `package.json` and `package-lock.json` at the
root: a pinned Node distribution and the `npm ci` closure. Go, keyed by the
named module's `go.mod`: a pinned Go distribution, the module cache that its
`go.sum` pins, and the pinned binaries the recipe runs. Each pinned
distribution and binary is part of the builder's fixed toolchain digest
below. The pinned set is in
[`projectimage/go_toolchain.go`](../daemon/internal/projectimage/go_toolchain.go)
and the [script-tools note](../devlog/2026-10-27-1345-go-image-script-tools.md).
Freeside has no root `go.mod`; its image names `daemon/`, a module the owner
chose ([Go project-images note](../devlog/2026-10-21-1342-go-project-images.md)),
so `bash scripts/check.sh` runs its `daemon`, `docs`, and `api` checks, and
every `scripts` step, with networking disabled. The Go path is its own unit (#2115, `kind:contract` because the
image record gains the Go manifest hashes) and is needed before Freeside is
onboarded (Section [11](#11-roadmap-build-order-and-coordination)). Revision
113 lets one project image carry more than one toolchain path, each keyed by
its own module directory, when a repository's checks need them, as
Freeside's will carry Go and Swift (#2881). A Go room's build and lint caches
start empty under the room's own home, or are seeded from the trusted build
cache (Section [6](#6-verification), Trusted Build Caches); the module cache
baked into the image is separate from both.

The declared verification recipe runs verbatim with networking disabled. The
builder proves both that this clean run passes and that the baked dependency
material is load-bearing or unnecessary for the recipe. A probe masks that
material: preparation must either fail by attempting the registry or network
access the positive run did not need, or succeed and pass a second complete
recipe proof without the cache. In the latter case, each recipe command gets
a fresh exact-commit workspace; both its image-owned preparation and the
command run with the cache masked and networking disabled. Installation alone
is insufficient. This admits dependency-free and other cache-independent
projects by execution, without inferring support from lockfile shape.
A candidate that changes the dependency closure
beyond the baked inputs fails loudly and requires a new reviewed project
image, unless the policy-gated rebuild below applies. Verification never
fetches a missing dependency.

**Reuse across compatible commits (revision 81).** A project image is bound
to the environment it baked, not to the commit it was built from. The image
record names its build commit and its environment inputs: hashes of the
dependency manifests it seeded and one digest of the builder's fixed
toolchain and preparation sources, beside the recipe digest and base image.
The image is admissible at a run base when that base is its build commit, or
when at the base every recorded environment input is unchanged, no input the
toolchain cannot serve is present, and the tree declares no verification
recipe other than the baked one. The exact conditions are stated on
`ProjectImage.AdmissibleAt` in
[`domain/project_image.go`](../daemon/internal/domain/project_image.go), with
their reasons in the
[environment-compatibility note](../devlog/2026-10-06-0758-project-image-environment-compatibility.md)
and, for Go inputs, the
[Go project-images note](../devlog/2026-10-21-1342-go-project-images.md).

Repository identity, the fixed preparation command, and recipe approval
against current policy are checked as before. Every boundary that binds an
image to a base (composition preflight, daemon start, publication and its
handoff check against the tip, and readiness re-entry) re-derives the verdict
from the immutable record and the exact base tree; none stores or trusts one. The one exception is a repair
task's writer at composition (project-image upkeep below). The publication
lane decides immediately before it builds a verification room, so finished
verification evidence is never judged again. A handoff check or re-entered
cycle whose image cannot serve its base holds while project-image upkeep below has a
resolution pending; otherwise it stops on an attention item that carries the
pull request. Either way it does not fail the lane. A record built before
environment evidence existed carries none and stays admissible only at its
build commit, so reusing it takes one rebuild, which project-image upkeep
below performs. Compatibility selects the environment and nothing else: the
run's own base and candidate are still verified in fresh networkless
workspaces (except a repair task's base, project-image upkeep below), and
the build's proof at its own commit never stands in for that evidence.

**Policy-gated rebuild.** A dependency change stops costing a human round trip
when it stays inside the project's declared policy. The gate holds when:

- The candidate's dependency-manifest delta is lockfile-consistent.
- For a Go image (revisions 92 and 102), the candidate's `go.mod` and
  `go.sum` are readable and in Go's own shape, and `go.sum` pins every
  module `go.mod` requires. The build resolves every Go module from one
  proxy, so that proxy's host is the authority the registry clause below
  checks (#2337). A candidate that adds a Go input no project image serves,
  or whose `go.mod` or `go.sum` the gate cannot read, keeps the fail-loud
  path (#2115). The Go clause's exact checks are in `daemon/README.md`
  ([Rebuild A Project Image For A Dependency Change](../daemon/README.md#rebuild-a-project-image-for-a-dependency-change)).
- Every added or changed package, or Go module version, resolves from an
  authority in the project's registry set, the operator's declared set plus the project's
  adopted hosts (Section [5.8](#58-control-plane-trust); the same set `provider_registry` exposes to
  the writer, Section [5.4](#54-credential-modes-egress-profiles-and-concurrency); the builder reads it whatever the writer's profile,
  since builder fetch authorization and writer egress are different concerns).
- The verification recipe is unchanged.

The gate also runs when no dependency changed but the recorded toolchain and
preparation digest differs from the running binary's, which is what a daemon
upgrade produces (revision 98). With both manifests equal, such a delta meets
every condition above, so this widens when the gate runs, not what it admits.

Under those conditions the reusable builder rebuilds the project image from the
trusted recipe, reruns the networkless positive run and the masked-cache proof, and
records the new provenance, and the run resumes against the new digest-pinned
reference without an AttentionItem. Any other delta (a new authority, an
unpinned or VCS source, a recipe change, a failed positive run or probe) keeps
the fail-loud path above. The gate is a machine check, never a widening of the
writer's network: the writer still never fetches during verification, and the
human still sees every dependency change in the PR diff and in the image
provenance record.

**Project-image upkeep (revision 98).** Freeside keeps each project's image
working by itself, and no step of that upkeep is a human chore. The normal
loop is a person reviewing a PR or tapping a card, not re-onboarding a
project or running an older daemon binary until its tasks drain. Each
managed repository has one admitted-image pointer per agent base it uses.
The pointer names the image record that new work on that base starts from.
`freesided onboard` seeds it (Section [10](#10-operations-and-onboarding)), it replaces the single image the
daemon is configured with today, and only the trusted builder advances it.
Image records stay write-once. The pointer picks an image but never vouches
for it: every boundary above still re-derives admissibility from the record
and the exact base tree. Section [11](#11-roadmap-build-order-and-coordination) row 12 orders the work.

- **Triggers.** A permanent trusted-config job, image upkeep (Section [5.16](#516-the-durable-scheduler)),
  checks a project at three points:
  - when its default-branch tip advances, whether or not a bound PR caused
    it (the reconciler watches the tip of every onboarded project, not only
    the base of a task in review);
  - when the daemon starts;
  - on the doctor's schedule, as a backstop for a missed tip advance
    (Section [10](#10-operations-and-onboarding)).
- **Three verdicts at the tip.** If the pointed-to image is admissible at
  the default-branch tip (Reuse across compatible commits), the job does
  nothing. Otherwise it runs the policy-gated rebuild's gate on the delta
  from the image's build commit to the tip. If the gate admits the delta,
  the reusable builder rebuilds from the trusted recipe at the tip, reruns
  the networkless positive run and the masked-cache proof, records the
  provenance, and advances the pointer, with no AttentionItem. If the gate
  refuses, the job evaluates every gate clause before it classifies the
  refusal, so a refusal counts as policy-only only when no other clause
  also refuses. The classes are:
  - *Policy clause only.* The recipe digest changed at the tip, a package
    resolves from an authority outside the registry set, or the project
    has no registry set. Recipe approval and the registry set
    are trusted policy, and an approved adoption card is one of the
    reviewed changes Section [5.8](#58-control-plane-trust) accepts for them. The job raises one
    card, bound to its refusal record and to the exact recipe digest or
    registry hosts. Approving the card is the adoption: the daemon records
    that digest or those hosts in its own trusted policy, for the card's
    repository only. Upkeep then builds a new image at the tip under the
    adopted policy, with the same positive run and masked-cache proof, as
    onboarding does. An adopted host is held to Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)'s registry
    criterion, so the operator approves a host card only for a public
    package registry. A declined card records nothing, and the refusal has
    no pending resolution. The policy-gated rebuild's unchanged-recipe
    clause stays as it is.
  - *Repair needed.* The positive run or the masked-cache proof fails at
    the tip, the install fails deterministically under #1792's
    classification, or the delta carries an input the gate never admits (an
    inconsistent lockfile, an unpinned or VCS source). The fix is a
    repository change, so the daemon submits a maintenance task through the
    Section [5.12](#512-workflow-definition-initiators-and-artifacts) submission primitive, with the refusal record as its
    source. The task passes specification approval, the agent's PR, and the
    human merge gate like any task. Its merge advances the tip, which reruns
    the job.
  - *Host fault.* The builder, the runtime, or the daemon's rebuild
    configuration failed, or the build timed out, for a reason outside the
    project. The job raises a `system_health` item through the doctor's
    converge pattern (Section [10](#10-operations-and-onboarding)) and retries on the next trigger. A host
    fault never opens a task.
  - *Unsupported Go input.* The tip holds a Go input no project image
    supports, or a `go.mod` or `go.sum` the gate cannot read, the Go
    clause's fail-loud path above. It raises neither a card nor a task. A
    Go module change the gate reads is classed like an npm one (revision
    102).
  - *Swift manifest change.* The tip changes a Swift package's
    `Package.swift` or `Package.resolved`, or holds a Swift input no project
    image supports. The gate never admits such a change by itself. When
    the tip's manifests are readable and the tip holds no input an image
    refuses, the job raises one adoption card, bound to its refusal record,
    the package directory, and the SHA-256 digests of both manifests at the
    tip; the card also carries the policy-clause facts its refusal names.
    Approving the card records that pair for the card's repository only,
    and upkeep then builds a new image at any tip whose manifests equal an
    adopted pair, with the same positive run and masked-cache proof. A
    declined card records nothing. A publication rebuild never reads an
    adopted pair, so a candidate that changes a Swift manifest still
    stops. An unsupported Swift input or an unreadable manifest raises
    neither a card nor a task (revision 148).
  - *Unsupported npm input.* The tip holds an npm input no project image
    supports, or changes `package.json`'s `overrides`, `workspaces`, or
    `packageManager`. Such a change is usually deliberate, and a repair
    could only revert it, so it raises neither a card nor a task.
- **A maintenance task runs on the image it fixes.** Its base is the refused
  tip, where no image is admissible, so an ordinary hold would make it wait
  on itself. It is therefore the one exception to composition's
  admissibility check, and the exception is narrow: it covers only a
  daemon-origin task whose source is a repair-class refusal record for the
  same project. Its writer starts in the pointed-to image even though that
  image doesn't serve the task's base. The refusal record, which is the
  trusted builder's failed run at that exact tip, stands in for verifying
  the base. The candidate is verified only in an image the builder builds
  and proves at the candidate head, under the gate's conditions measured
  from the pointed-to image's build commit. Publication re-derives that
  image's admissibility at the candidate head as it does for any run. If
  that build fails, the run fails like any failed verification. Nothing
  else relaxes.
- **Holds, not blocks, while a resolution is pending.** A task whose base
  needs a rebuild that the job will perform waits under a visible hold. A
  task whose base was refused waits under a hold that names the pending
  adoption card or maintenance task. Either hold releases once an admitted image
  serves the task's base. The advanced pointer does that for a base at the
  tip; a task on an older base can use any write-once record that still
  serves it. A task ends in the blocked outcome #1784 defines only when its
  refusal has no pending resolution (an unsupported Go, Swift, or npm
  input, a declined adoption) or when no admitted image can serve its base.
- **Serialization.** How many builders run at once is the builder limit in
  the instance settings (Section [10](#10-operations-and-onboarding),
  Environments), starting at one, and each runs within a bounded time
  (revision 125; not built yet, Stage 2 of tracker #3201). Until Stage 2
  lands, one builder runs at a time per daemon. An upkeep rebuild and a
  run's policy-gated rebuild take turns on the project's pointer: the
  second re-checks admissibility against the pointer the first advanced
  before it builds. Neither holds the
  publication lane while it waits. After a daemon upgrade, the start trigger
  checks every project right away. The bound, the queue, and the recorded
  refusal classes are in `daemon/README.md`
  ([Keep Project Images Current](../daemon/README.md#keep-project-images-current)).
- **The trust boundary is unchanged.** No gate clause widens. The
  toolchain-only delta touches nothing the recipe or the registry set
  governs, and an adoption changes image policy only through the Section
  [5.8](#58-control-plane-trust) control-plane gate, whose route here is the approved
  adoption card. The writer never fetches during verification, and
  admitted images stay registry-resolved digest references. Whether the
  builder's install is held to the registry set at the point it connects is
  still #1793's question.
- **Agent-base upkeep keeps the Claude base current.** The pinned vendor
  CLIs in the agent bases go out of date too. A cadence-driven maintenance
  task against the Freeside repository, onboarded as a project, proposes a
  pinned-CLI bump in `images/`. After the merge, and once a daemon that
  pins the same CLI build is installed, the daemon builds the base from the
  repository's merged tip, runs the image-side probe above on that exact
  image, and admits its digest. It builds only from the one repository the
  operator names, and only a tip whose pin equals its own. Project-image
  upkeep then rebuilds each project on the new base through the ordinary
  gate, and a writer starts on the rebuilt image only after the adapter's
  conformance proof passes on it. A run's own rebuild never moves the base.
  The Codex base and the exporter stay operator-built (#2338).

Every runnable agent-base and project-image reference is a
registry-resolvable `name@sha256:<digest>` and is admitted by digest, never
by tag. A local content-store digest without a registry identity is not a
runnable reference on Apple `container` 1.1.0. Where that runtime also
cannot use a locally built `name@digest` as a build base, the builder may
use a tag for that build-time hop only, after verifying its digest, and must
record the exact base digest in the derived image. The image supplied to
ward remains a registry-resolved digest reference.

#### Cordoned Runs: Agent Roles on the Host

**A cordoned run executes an agent role on a host, held by fixed denials
instead of a VM** (revisions 134, 137, and 150, #3472; the project settings
and runs on an extra host not built yet, tracker #3619, and the network's
second step held on tracker #3462). It runs on the daemon's host or on an
extra host enrolled to
the daemon (Execution Hosts, below), as that host's **run account**: the
owner's account on the daemon's host, and on an extra host the standard
account `agent`, the account and desktop session the owner's own unconfined
agent sessions already use there.
One daemon, on the daemon's host, starts every host's runs. The agent CLI and
every process it starts run as ordinary processes under the run account, with
no VM and no second account, and share the host's memory and CPU the way
hand-run sessions do. The whole CLI starts inside the cordon, with its own
sandbox off, so its own file tools are held, not only the commands its shell
runs. The **cordon** is a short list of fixed denials on an otherwise open
machine, not a deny-by-default box: what it doesn't deny, the run may do. Why:
a warded run holds a VM whose memory never returns to the host, so the
reference host carries far fewer warded writers than the six to ten hand-run
agents the owner runs on it at once
([cordoned runs note](../devlog/2026-11-20-2237-cordoned-runs.md), superseded
on the role split by
[cordon every role](../devlog/2026-12-09-0934-cordon-every-role.md)), and more
hosts are for capacity first, the owner's hand-run workflows on dedicated
machines with no step a person repeats per host or per run
([cordoned hosts note](../devlog/2026-11-25-0151-cordoned-runs-on-hosts.md)).
The measurements behind this section are in
[`docs/spikes/cordoned-writer.md`](spikes/cordoned-writer.md) (#3463),
[`docs/spikes/cordoned-verifier.md`](spikes/cordoned-verifier.md) (#3526), and
[`docs/spikes/cordoned-shared-host.md`](spikes/cordoned-shared-host.md)
(#3596), which ran the cordon as `agent` on the Mac mini beside the owner's
own sessions, with stand-ins for the daemon's launch.

**Two modes, and every role follows the mode (revision 150).** A project runs
in one of two execution modes (a project setting, separate from Operating Modes
below), with no mixing:

- **Cordoned mode (the default).** Every agent role runs on a host under the
  cordon: the specifier, researcher, implementer, remediator, reviewer, and
  shadow reviewer alike. Every recipe command runs on a host as a cordoned
  check, unless the operator's explicit setting sends a task's macOS-host
  commands to the slot executor (Cordoned Verification, below), and cordoned
  mode starts no ward for any role or check (image and build-cache upkeep are
  unchanged, Cordoned Verification).
- **Ward mode.** Every agent role runs in a ward on the daemon's host, and
  every candidate is verified in a clean room as a warded candidate is today
  (the project image's ward room, and the macOS verification executor's slots
  for macOS-host commands).

A project moves to cordoned mode only once every cordoned launch its roles and
recipe need has passed conformance; until then it keeps running as it does
today, a project with no project image included, the one exception to no
mixing. How an existing project moves, Freeside's own included, and what
happens to its `history` commands, stays with #4003 and the units this revision
calls for. A task's mode can only tighten once the task is admitted. A move to
ward mode, by its project's setting or its own, applies from the task's next
admission, and from then on every role and check of the task runs in ward mode,
so a candidate a warded run helped write is always verified in ward mode. A move
to cordoned mode applies only to tasks not yet admitted.

Every role's cordoned launch and every cordoned check runs on any eligible
host, the daemon's or an extra one (Execution Hosts, Placement; revision 155,
replacing revision 150's rule that the specifier, researcher, reviewer, and
shadow reviewer stay on the daemon's host; their launches on an extra host
are not built yet). Import and publication stay on the daemon's host. A
cordoned-mode project's specification, research, and review wait under a
visible hold only while no eligible host can take them, and never move to a
ward. The Simulator and desktop-control settings below still cover writers
and checks only, never the specifier, researcher, or reviewers.

**When a run is warded instead.** By its project's or task's mode, never by
whether the owner is present. A run is warded when its project is in ward mode,
or when its task is put in ward mode by the operator's per-task setting (only
in a project that has a project image), and for no other reason. The operator
chooses ward mode for material the owner doesn't trust, or for a grant of
something sensitive beyond the project (#3471). Admission reads that setting
and never infers trust from a run's inputs. A warded run runs on the daemon's
host (Execution Hosts). A project with no project image (Golden Agent and
Project Images) is never in ward mode, so ward mode and a per-task
ward-mode setting for it are refused, never served cordoned. The class never
changes silently: admission records the class a run gets, and a run whose
required class has no current proof, or whose harness has no conformance record
covering the cordoned launch (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Admission), is
refused under a visible hold, never moved to the other class.

**The denials.** Each is a capability the class proves (the list at the head
of this section), rechecked by the probe before every unattended job, on each
host. They are a fixed list: they name the run account's credentials and
Freeside's state, not everything a person keeps on a shared account, and a run
can read what the list doesn't name (Section [14](#14-risks); #3600, #3603).

1. **No secrets.** A run can't read the run account's credentials, such as SSH
   keys, forge, cloud, and agent logins, and browser profiles, or the login
   keychain, or use one through a service that holds it, such as the SSH
   agent or another key agent's socket. On an extra host these are the
   owner's own, kept on `agent` by the owner's unconfined sessions.
2. **No Freeside state.** A run can't read or write any instance's daemon state
   on the host, `prod`'s, `dev`'s, and every `ephemeral` root's, wherever the
   root sits, or the credential volumes that hold the enrolled tokens, or reach
   them through the container runtime's service, which runs as the owner,
   mounts any volume it is asked to, and reaches every live ward; the cordon
   denies the run that service. #3470 proves the rule against a root outside
   the default places and against the runtime. Instances share the run
   account, so the cordon denies all of them, not only the launching
   instance's. On an extra host the rule covers whatever Freeside keeps
   there, the program that starts runs and its state included.
3. **Nothing started outside the cordon.** A run can't start anything
   through launchd or Launch Services, install a launchd job that loads
   later, such as at the owner's next login, or reach the Simulator's
   services, which run a device's processes as the run account outside the
   cordon. Only its project's Simulator setting lifts the last, on an
   eligible host (Seeing its own work, below).
4. **No reach into other processes.** A run can't signal, stop, restart, or
   attach to a process outside the run, the daemon's included, or connect to a
   socket any instance's daemon serves, such as its control socket, wherever
   the socket sits, or to the program that starts runs on a host, other than
   the run's own proxy and page-fetch endpoints under `host_web_read`. That
   socket trusts any caller on the daemon's account, so without this denial a
   run would be the operator (Section [10](#10-operations-and-onboarding)),
   and a run that reached a host's launcher could start a command under a
   rule file of its own choosing. #3596's stand-in launcher was reachable from
   a run, so #3623 proves this rule on an extra host.
5. **Nothing the gates trust.** A run can't write anything the daemon, import,
   clean verification, or publication trusts, other than the two per-user
   places Xcode's tools share (below): the daemon's binary, state, and
   scratch, the program that starts runs on a host, and the macOS verification
   executor's installation, toolchain, and caches. It covers every program
   Freeside runs outside the cordon on any host, such as git for the checkout,
   the container CLI, the pinned agent CLI, the Simulator shutdown, and the
   system tools it calls by name: Freeside runs each from a path the cordon
   denies writes to, never one found on a `PATH` the run can write, and the
   version-manager directories on a run's `PATH` (Tool versions, below) are
   writable by runs. The cordon meets this rule whether or not those inputs
   are later made unwritable by the run account. A cordoned check is not among
   the gates it protects: a check runs on the `PATH` and caches a run can write
   (Cordoned Verification). The owner's temporary directory and Clang module
   cache, which Xcode's tools share with every process on the account, stay
   writable (Section [14](#14-risks)). A run can't read or write another run's
   checkout or its CLI configuration and saved sessions, whether on the same
   task or another: another writer's worktree, a check's checkout, or another
   run's saved session. **Review floor (revision 150):** a cordoned reviewer
   (routed or shadow) runs with fresh context against a checkout it can't
   write, and can't read its task's writer worktree or any writer run's saved
   session (denial 1 already closes the owner's own agent configuration). This
   floor is a requirement on the cordoned review launch, not built yet; a
   cordoned review runs only once the class's proof on its host and the
   adapter build's conformance record both show it (Section
   [5.4](#54-credential-modes-egress-profiles-and-concurrency), Admission).

No rule hides one process's environment from another on the same account, so
no process the daemon starts, the daemon included, carries a secret in its
arguments or environment. #3550 moved out the last secrets that did: a
one-shot model call reads its token from a pipe, and a token-bearing git
command reads its header from a file written for that command alone, in a
daemon credentials directory the cordon denies. The cordoned class is not
admitted before #3550 (Section [14](#14-risks)). On an extra host the owner's
own unconfined sessions share the run account, so a run reads their
environment and they read a run's; the program that starts runs carries no
secret in its environment either.

**The harness's review of each action is a second check, not a boundary.** A
cordoned run's CLI runs with the harness's model review of each action and
nobody waiting on a prompt. In #3463's one probe, it refused a destructive
step planted in the worktree, the run carried on, and its result named the
refusal; nothing more is claimed for it. That behavior is a pinned-CLI
empirical contract, re-checked on every CLI version bump
(Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)), and no
denial above rests on it.

**Seeing its own work is standard.** With no setting, a cordoned writer may
render its views in-process, run the Mac app it built as the run's own child,
started from its binary and never through Launch Services, open a web preview
of a server the run starts itself, and load its own pages in a headless
browser. The browser's own sandbox is off, because it can't nest inside the
cordon's, so the cordon is the only wall around a page's content (Section
[14](#14-risks); #3596 measured Chrome, not Chromium). What a run sees is for
the agent: a writer's screenshot is never evidence, and capture stays the
verifier's (Section [5.15](#515-evidence-and-images)). Building for the
Simulator needs no setting. Two things need a standing project setting, never
a default. Each is honored only on a host whose run account isn't the daemon
owner's, so never on the daemon's host, and each records the run as
uncordoned, never as cordoned:

- **The Simulator.** Its services and every process inside a device run as
  the run account outside the cordon, and the run wrote the app the device
  launches, so a run with a Simulator can step around every denial (#3526).
  #3596 measured a run that built an app, booted a device, and took its
  screenshot. The run-end proof doesn't see a device, which outlived it, so
  export waits on a second condition. Freeside gives each run a prefix for
  the names of the devices it creates, and the host records the devices that
  exist before the run starts. At the end it shuts down and deletes each
  device that carries the prefix and wasn't there before, and shows its
  processes gone. It never touches another device. Any other device, in any
  device set, that wasn't running at the start and is running at the end
  holds the export until it stops: macOS doesn't record which run made a
  device, so it may be the owner's. The hold has no timeout, shows as a
  health notice, and also covers a run that was canceled, stalled, or lost.
  Two limits are accepted (revision 141): a stopped device without the prefix
  stays, with whatever the run put in it, so a run can stop one before it
  ends and avoid the hold; and a device already running when the run started
  isn't covered, so a run could use one of the owner's and leave its app
  there. Two launchd services also outlive the shutdown (Section
  [14](#14-risks)).
- **Desktop control.** One setting covers screen capture and input: capturing
  a window or the screen, a screenshot of a Mac app window with a system
  capture tool included, and clicking and typing, a browser driven on screen
  included. It needs the host's screen-recording and accessibility approvals,
  which an administrator gives at the host's console as fleet setup and
  Freeside never asks for per run (Execution Hosts, Host states). It is
  offered only while the run account holds the console, because the
  off-console case is unmeasured, and the daemon admits at most one run with
  the setting per host at a time. The rule: a run whose project lacks the
  setting can't capture the screen or post input. macOS charges both approvals
  to the program that starts runs, so on an approved host they reach every run
  it starts plainly (#3596 items 4 and 5). Cordoned runs there can be kept from
  them, and the host's own cordoned pass shows that they are. Until a host that
  holds either approval has a current pass made under the approvals it holds
  now, it runs only projects with the setting, so one run at a time, whether or
  not the run account holds the console. While it has one, it takes cordoned
  writers and cordoned checks, beside its one desktop-control run. This is
  decided per host, and the refusal holds in every operating mode. Among the
  hosts that can't have that pass and keep the fallback are one where the
  program that starts runs is inside an app or other bundle, one where it is
  started from a terminal, since macOS then charges the terminal, and one that
  holds only one approval, which can't run desktop control either. A
  Simulator-only run stays refused on a host that holds either approval,
  whatever its proof; a project with both settings runs on one that offers
  desktop control. A host that holds neither approval runs everything else. The
  pass shows only what it tries: capture, input, and Accessibility routes that
  rest on those two approvals. System Events acts with its own approvals, so it
  isn't in the proof; it was refused to a cordoned run, for want of consent,
  when measured. Section [14](#14-risks) holds the risks this leaves.

**The run account bounds such a run.** Device processes, and commands a
desktop run types into another app, run as the run account outside the rule
file and outside the run-end proof. On `agent` that reaches everything `agent`
can, other runs' worktrees and later runs' tokens included (Section
[14](#14-risks)), which is why neither setting is honored on the owner's
account. The daemon admits at most one Simulator run per host at a time, as it
does a desktop run, because a device without its run's prefix can't be told
from another run's; a run whose end is held counts (revision 141). Revision
134's per-run grants (#3473, #3478) are gone.

**How an uncordoned run is admitted.** `unattended` admits one only on a host
whose run account isn't the daemon owner's, on a proof of its own that keeps
every denial its project's setting doesn't lift (Operating Modes); the
daemon's host is never eligible. A launch whose project has a setting and that
finds no eligible host waits under a visible hold that names why, and never
runs without the setting. Its run-end proof covers the run's own sandboxed
processes, and a Simulator run exports only once the devices it marked are
gone too and no other newly running device remains (The First Ward Gate).
A setting waives no denial (Section
[3.1](#31-autonomy-inside-the-ward)); it lifts its own part and records the
run as uncordoned. Section [10](#10-operations-and-onboarding)'s rule that
host-side runners are `ephemeral` only names it as an exception.

**Tool versions.** Each project's own files pick its tool versions through
the tool's native manager: Go through `go.mod`, Rust through rustup, Swift
through Xcode, Python through uv, and Node, Erlang, Elixir, and small
command-line tools through mise. Freeside resolves no version. The fleet
repository installs the managers on each host, and a run's `PATH` gains one
fixed list of their directories, the same on every host. Nothing outside a
confined run reads a repository's manager configuration. Tool and dependency
caches are shared across runs, so builds start warm. #3596 measured Go, uv,
and cargo fetching tools and dependencies and building; a `toolchain` line in
`go.mod`, a rustup toolchain download, and switching Xcode versions are
unmeasured.

**What a cordoned writer can do from day one,** within the limits above: build
and test with warm caches; fetch dependencies and tools over the open network
(Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)); keep
long-lived helpers alive while it runs, which end with it; see its own
work through the standard ways above, and, with its project's setting on an
eligible host, the Simulator and desktop control; and let the operator watch
and steer it live (Writer Outcome Authority). The specifier, researcher, and
reviewers keep their narrower stage launch shapes (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Roles and Launch
Shapes).

**How it ends.** For a writer run, by the cordoned handoff (The First Ward
Gate): the daemon exports the worktree only after the run's host shows that no
process of the run is alive and, for a Simulator run, that the devices it
marked are gone and no other newly running device remains. For the specifier,
researcher, and reviewers, the run's host likewise proves that no process of
the run is alive before the daemon accepts its outputs or releases its slot.
The transcript is evidence, never an outcome, as for a warded writer (Writer
Outcome Authority).

**Where it runs.** Every role's cordoned launch and every cordoned check runs
on any eligible host, the daemon's or an extra one (Execution Hosts,
Placement; revision 155), in every instance tier
(Section [10](#10-operations-and-onboarding), Environments). Its credential,
network, and capacity are in Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency); `unattended`
admits it on its own conformance on its host (Operating Modes).

**It reports its class and its host.** A cordoned run records and reports its
isolation class wherever a warded run reports its own: its admission, its
record, and the clients (#3474). It is never recorded or shown as warded. Its
record names its host (Section [8](#8-observability-and-optimization-telemetry)).

**What it can't be promised** is listed in Section [14](#14-risks), Cordoned
runs on a shared account.

#### macOS Execution: Linux-First Cores and a Credential-Free Verifier

A Swift project in ward mode is managed Linux-first (revision 96): its
specifier, researcher, writers, and reviewers run in ordinary Linux wards
against a Swift project image, so every credential-bearing stage there keeps
the ward handoff gate and the proven egress boundary above. In cordoned mode
(the default; revisions 134 and 150), every role runs cordoned on a host
(Cordoned Runs), where writers can also build and run the Apple-only modules
and verification runs as cordoned checks on a host. Swift is the builder's
third toolchain path beside Node and Go, keyed by the `Package.swift` and
`Package.resolved` of the package directory the image names: a pinned Swift
distribution, the system libraries the project declares, and the dependency
closure as bare mirrors of every repository the resolver fetches, including
submodules and the platform-conditional packages that `Package.resolved` does
not pin. The closure is discovered by one proxied resolution at build time and
then baked; the offline proof resolves and builds with networking disabled, and
a `Package.resolved` the mirrors cannot satisfy fails the build (#2183). A
project qualifies once its core modules build and test on Linux with the
Apple-only modules declared in its manifest, not discovered by the build;
Freeside's `app/` has its module split (#2182), and Straylight still needs one
(Section [11](#11-roadmap-build-order-and-coordination)).

macOS is a verification tier, used as briefly as possible. The **macOS
verification executor** is a credential-free host-side execution class for the
Section [5.6](#56-the-gauntlet-workspace-handoff-import-and-clean-verification)
clean verification of a project's Apple-only modules: it runs the trusted
recipe against the daemon-materialized exact head and authors only the evidence
channel. It serves ward-mode candidates' macOS-host commands, and a
cordoned-mode task's candidates only by the operator's explicit setting when
the project has a project image (Cordoned Verification, revisions 137 and 150).
It never runs an agent, and it holds no provider or GitHub credential and no
placeholder, so it sits outside the credential modes (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency)) and needs none of
the cordon's denials of a writer, which holds a token. It is a verification
room (Section
[5.6](#56-the-gauntlet-workspace-handoff-import-and-clean-verification)) on the
daemon's host, in-process, and never a separate agent or product; slots on
another host wait with warded launches there (Execution Hosts). One
installation serves every managed project, and concurrency comes from slots,
not machines: a pool of unprivileged accounts, one per slot, with a job
running as its slot's uid. Each job is confined four ways, and each
confinement is conformance-proven and probed live, as the slot uid, before the
recipe runs:

- **Network access is limited to the slot's own ports on the host.** A
  sandbox profile on the recipe's process tree lets the job bind and
  connect, over TCP or UDP, only at its slot's reserved ports on the host's
  own addresses, so a recipe command can run a loopback test harness such
  as the convergence pass, and denies every other network operation: other
  ports, local sockets, name resolution through the system resolver, and
  off-host connections. The sandbox can't tell loopback from the host's
  other addresses (its LAN or Tailscale address), so the allowance covers
  each of them at the reserved ports; that traffic never leaves the host. A
  slot's reserved ports are a small fixed set, disjoint from every other
  slot's, outside the host's ephemeral port range, and never a port the
  daemon listens on, so the daemon's API and other host services stay out
  of a job's reach. Packet-filter rules keyed on the slot's uid add a
  second layer for off-host traffic only: they drop every off-host packet
  of a socket the uid owns, in and out, so a sandbox escape still cannot
  reach the network, and they leave the loopback interface, which carries
  the slot's traffic to the host's own addresses, to the sandbox. The probe
  refutes every port outside the reserved set (a listener the daemon holds
  included) and the system resolver under the sandbox, refutes off-host
  reach under both layers, and checks before each job that nothing else
  listens on the slot's reserved ports, on any of the host's addresses,
  over either protocol. The sandbox alone holds the line on the host's own
  addresses, and that is enough: the plan never counted the packet filter
  there, because whether a host's packet filter sees loopback at all
  depends on rules other software loads, and a sandbox escape already
  reached all of loopback. Why the packet filter does not close
  loopback or the system resolver is in the
  [macOS verifier note](../devlog/2026-10-22-1205-macos-verifier-executor.md);
  why the reservation takes this shape is in the
  [loopback ports note](../devlog/2026-11-12-1107-macos-job-loopback-ports.md).
- **Writes are confined to the job directory** by the same sandbox profile;
  the probe writes outside it and must fail.
- **Dependencies come from a trusted offline cache keyed by digest.** A
  `Package.resolved` whose digest the cache does not carry fails closed, and
  verification never fetches.
- **The slot's home is reset between jobs** from an empty template, so
  nothing a candidate wrote survives into the next.

The slot never logs in, so it has no window-server session; the spike that
showed the app suite's SwiftUI rendering works without one is in the [macOS
verifier note](../devlog/2026-10-22-1205-macos-verifier-executor.md). The
executor plugs in at the verifier's room seam, so no trust decision moves:
recipe resolution, head binding, and evidence stamping stay with the verifier.
Each command of a trusted recipe names the kind of room that runs it, the
project image or the macOS host, so one recipe verifies a repository whose
checks span both; Freeside's `app/` is onboarded this way (Section
[11](#11-roadmap-build-order-and-coordination), revision 113). Which class
serves a recipe command is the daemon's choice, by the mode and the rules in
Cordoned Verification below, never the recipe's. The executor is admitted in
`unattended` (Operating Modes) as one of three host-side exceptions, beside
the cordoned class and an uncordoned run on an extra host, under its own
capability declaration, `supports_credential_free_host_verification`, proven
by the full conformance pass and rechecked by the pre-job probe. The Section
[10](#10-operations-and-onboarding) rule that confines other host-side runners
to `attended_dev` and `ephemeral` names all three as its exceptions.

Named residual: candidate test code runs as a pooled uid on the operator's
host rather than in a VM. The sandbox profile and uid separation, with the
operator's state and credentials at `0700` and `0600`, bound what it can
read; a sandbox or kernel escape reaches the host. That is the same class the
warded verifier names, with a wider blast radius. The escape residual is unchanged by the loopback reservation, since
an escape already reached all of loopback, but the reservation adds two
narrower ones. A host process that binds one of a slot's reserved ports by
number during a job, on any of the host's addresses, is reachable from that
job; the pre-job check sees only a listener already present. And the
sandbox filters by port, not by address, so a job's listener on a reserved
port also accepts connections that arrive on the host's other addresses:
other uids on the host can connect to it, and off-host connections to it
rest on the packet filter alone, one layer where every other off-host path
has two, and one the probe can't exercise, since no connection the host
makes to itself leaves it.

Writer work that itself needs macOS, such as running the app, driving its UI,
or an Xcode-only build, is not served by the executor. A cordoned writer
serves it (Cordoned Runs): it holds the identity's own token under
`subscription_contained` (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency)), builds the
app for macOS and the Simulator, and runs the Mac app it built and renders
its views on any eligible host; running it in a Simulator or driving it on
screen takes its project's setting, on a host whose run account isn't the
owner's (revision 137). Revision
95 had a host-run writer wait for `subscription_injected`, so that it held only
a placeholder, and revision 103 held that mode. Revision 134 replaces the
wait: the cordon's denials take the placeholder's place, the owner accepts
the residual in Section [14](#14-risks), and the hold on
`subscription_injected` stays. The **UI-writer tier**, a
Virtualization.framework VM, remains for macOS writer work that warrants a
ward; it is not scheduled, and
Phase 4 keeps it. The two-guest limit is a kernel quota per Apple host, not
only a license term, and the reference host cannot hold even two Xcode guests
(the quota, its rejected bypass, and the host's limits are in the
[macOS verifier note](../devlog/2026-10-22-1205-macos-verifier-executor.md)).

#### Cordoned Verification: Checks on a Host

**In cordoned mode, every candidate is checked on a host, after import, on a
fresh checkout of the imported commit, and no ward starts** (revisions 137 and
150, replacing revision 135's cordoned verifier, tracker #3619; built for
cordoned candidates on the daemon's host in #3627 and on extra hosts in #3863,
and for uncordoned candidates and the operator's slot-executor setting in
#3628). Local verification is a self-check on a host: the agent's own work
checked again. Its verdict proves that the recipe's commands passed on that
host for that commit, and no more: it doesn't prove a clean room. The
independent check is the project's CI and the owner's review of the pull
request
([cordoned hosts note](../devlog/2026-11-25-0151-cordoned-runs-on-hosts.md);
[cordon every role](../devlog/2026-12-09-0934-cordon-every-role.md)).
No check has run on an extra host yet (#3596 used stand-ins), so this section
states the design and the requirements on the unit that builds it.

**Where it runs.** A check is placed as a writer is (Execution Hosts,
Placement): first on the host that holds the task's worktree, which for the
first check is its writer's host, then on the least loaded eligible host.
Each check is a fresh checkout, so a remediation round, re-entry against a new
base, and the handoff check of a moved tip (Section [7](#7-review-policy)) go
to any eligible host when the writer's host is busy or gone.

**What holds it.** A check runs under the same cordon as a writer, as the
host's run account, with every writer denial, and holds no provider or GitHub
credential and no placeholder and runs no agent, so it sits outside the
credential modes (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency)). Its end is
proven as a writer's is before the host reports a verdict. The verifier's
shape doesn't change: the daemon reads the trusted recipe from the
daemon-observed default-branch commit that anchors the cycle (the cycle base,
or the audited default-branch tip for a handoff merge check; revision 160),
binds that recipe to the imported commit, the host runs each command in a fresh
workspace made from that commit, and the verdict is bound to the commit and
recipe digest. Each observed default-branch recipe digest is recorded once and counts while a
stored project (enabled or not) or a flag-composed daemon's served project
names that repository and branch: storage-level evidence and proof gates accept
any such recorded digest (as they accept any stored project's explicitly
approved recipe), while the engine accepts it only for a cordoned cycle of that
repository and branch. When the default branch advances to a
commit with a new recipe before handoff, the handoff check verifies the
prospective merge under the audited tip's recipe without firing recipe
divergence or a revoked-recipe hold: a re-entry cycle's in-place handoff
publishes, while a first publication stops at the publication gate in a
rerunnable base-advanced block without publishing. Three edge cases govern that
anchor: when the verification recipe at the cycle commit is absent, not a
regular file, or over the size limit, verification stops cleanly without
retrying, running checks, or publishing, and names that commit (an unparseable
default-branch recipe instead fails verification with a parse refusal without
running checks or publishing); when a feature branch edits the verification
recipe or repository instructions, verification and review still load them from
the default-branch commit and flag the candidate's edits; and in a private
repository without branch protection, direct pushes to the default branch carry
merge authority already under the personal-leverage model (accepted residual,
Section [14](#14-risks)). Recipe resolution, head binding, and evidence
stamping stay with the verifier. A check uses the run's
`PATH`, the tool and dependency caches every run shares, and the host's
network (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)),
which is why its verdict proves no clean room. Revision 135's walls are gone
for cordoned checks: the network rule of its own, the offline dependency
cache, the verifier rule file, and reserved ports.

**Which candidates get it.** The project's or task's mode decides (Cordoned
Runs); the recipe and the candidate never pick it.

- **Cordoned mode (with or without a project image).** Every candidate gets
  cordoned checks for every recipe command (an adopted hand-back head
  included, unless the operator's explicit setting sends a task's macOS-host
  commands to the slot executor), and no ward starts (revision 150). A recipe
  command that names the project image's room runs on the host as a cordoned
  check instead of starting a ward; a command that can run only in that room
  fails there and blocks publication, so a project with one stays in ward
  mode. A `history` recipe command keeps today's
  rule on the cordoned-check path (refused) until #4003 decides what happens
  to Freeside's own switch and its `history` commands. Image and build-cache
  upkeep, which keep a project image ready for ward mode, are unchanged in
  this revision. A project with no project image is never in ward mode,
  so every candidate of it follows this path.
- **Ward mode (project or per-task setting, only in a project with a project
  image).** A candidate is verified in a clean room as a warded candidate is
  today: each command naming the project image's room runs in that room, in a
  ward on the daemon's host, and each macOS-host command runs in the macOS
  verification executor's slots (macOS Execution).

A candidate an uncordoned run helped write is checked on a host whose run
account isn't the daemon owner's, under the same project setting, and its
verdict is recorded as uncordoned; every other cordoned check's verdict is
recorded as cordoned. The class never changes silently: each check's
admission records the class it got.

**When no host can take it.** A check waits for an eligible host under a
visible hold, and never moves to another room or starts a ward on its own. For
a project that has a project image, the operator may still send a project's or
one task's macOS-host checks to the slot executor by an explicit setting, and
those commands are recorded as the slot executor's; a verdict with any command
run on a host is recorded with that host's class (Admission, count, and
record).

**What still gates publication.** A failed required command blocks
publication at the re-gate, as any failed check does (Section
[6](#6-verification)). A project with no CI gets the same check, and its pull
request says that no independent check ran (Sections
[5.5](#55-the-ci-trust-boundary) and [5.15](#515-evidence-and-images)).

**Capture.** Unchanged: the verifier captures in-process renders only, never a
Simulator, a window, or the screen (Section [5.15](#515-evidence-and-images)),
and a writer's own screenshots are for the agent, never evidence. Verifier
screenshots are #472's.

**Admission, count, and record.** A cordoned check is a cordoned run with no
agent, not a class of its own: `unattended` admits it on the cordoned class's
conformance on its host, or an uncordoned run's (Operating Modes). It counts
against its host's cordoned count alongside every cordoned role launch (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Machine
Capacity). A verdict names the class and the host that ran each of its
commands, and one with any command run on a host is recorded and shown with
that class, never as the slot executor's or the ward's.

**Later.** Checking in the writer's own worktree, which saves the rebuild, is
deferred until rebuild time is measured to cost real capacity.

**The slot executor stays** for ward-mode candidates and for tasks with the
operator's explicit slot-executor setting (macOS Execution). **What a cordoned
check can't be promised** is in Section [14](#14-risks), Cordoned checks on a
host.

#### Operating Modes

Operating mode (`attended_dev` or `unattended`) governs the daemon instance and
is separate from a project's execution mode (cordoned mode or ward mode,
Cordoned Runs above; revision 150).

| Mode | Requirements and limits |
| --- | --- |
| `attended_dev` | May use a weaker runner class. Disables `auto_start`, automatic publication, and unattended escalation. Reports its isolation class honestly. |
| `unattended` | Requires all of these: successful conformance of the run's own class, including that class's handoff gate; a valid trust profile; an approved credential mode; every runner minimum of the run's class; current backup health including encryption status; and no blocking `system_health` item. The runner minimum is per class. A warded run needs the ward's handoff gate, the proven `supports_networkless_export` exporter boundary, and the proven `supports_enforced_provider_egress` writer egress boundary. A cordoned run (Cordoned Runs) needs the cordon's own capabilities, proven on its own host, and none of those three. A host-side run is admitted only as one of three, each with its own declaration current: the credential-free macOS verification class, with `supports_credential_free_host_verification` (macOS Execution), on the daemon's host; or the cordoned class on the host that runs it, which covers every cordoned role and every cordoned check with no separate class (Cordoned Runs and Cordoned Verification; revision 150); or an uncordoned run, only on a host whose run account isn't the daemon owner's, on a proof of its own that keeps every denial its project's setting doesn't lift (revision 137). |

Run the full conformance suite for every class at startup, after
configuration changes, and on the doctor's schedule, on each host that runs
the class, in its desktop session. Run a lightweight probe of the run's own
class before every unattended job.
Golden images pin CLI versions, and a cordoned run runs the macOS build of
the same pinned version on the host; the re-proof on each version bump covers
that build. Warded workspaces use VM-local disk.

Each completed, generation-current full pass durably records the backend's
proven class and capabilities with a monotonic proof generation and time. When a
recheck begins, it first durably supersedes the previous declaration, so that
declaration cannot admit while the recheck is pending. A failed pass records the
failure and invalidates the declaration. An unpersisted proof is not a proof:
the pass fails and the capabilities are never declared, because publication
follows the durable append. A recorded declaration can never exceed its class's
registered provable ceiling.

A declaration is per configuration, and for the cordoned class per host as
well: identical hosts never share a pass (Execution Hosts; revision 137). The
ward backend yields one configuration
per writer image, holds a proof for each image in use, and judges each by its
own newest record, so proving, failing, or retiring one image's configuration
never admits or refuses another's. A failed pass therefore closes only its own
configuration; the others close at their next scheduled re-proof or at a failed
pre-job probe. A configuration no attempt used since the previous scheduled
pass is retired by a superseding record and proved again on its next use.

An unattended admission is refused at the write boundary unless its capability
snapshot sits within the current durable conformance record for the
configuration it names; a conformance lapse closes new admission without making
recorded history unreadable. An admitted attempt starts only while the daemon
yields the configuration its admission names. So the declaration that gates a
new unattended admission is reconstructed from persisted conformance evidence,
never from transient process state.

Phase 1A.2 exception (owner decision, 2026-07-26; retired, kept here as its
record): until the encrypted checkpoint landed, unattended admission could
waive the encryption-state dimension of backup health, and only that
dimension, for one operator-named repository. It recorded every waived
admission and surfaced it as a `system_health` item that the validated
waiver kept visible without blocking (the [§4](#4-the-attention-model)
supersession rule). The encrypted
checkpoint landed before the Phase 1A exit, so a current build rejects the
`backup_encryption_waiver` as invalid configuration. The full rule is in
[history/decisions.md](history/decisions.md#revision-18) (revision 18).

Bootstrap exception: SwiftUI work that needs a macOS writer is exempt until
the cordoned class is admitted (revision 134; before it, until a UI-writer
tier existed). SwiftUI work whose verification the macOS verification
executor covers leaves the exception once that executor and the Swift project
image are conformance-proven (macOS Execution, revision 96).

#### Execution Hosts

An execution host is a machine that runs cordoned launches for exactly one
daemon (revision 137, replacing revision 94's ward runners; not built yet,
tracker #3619). The daemon's own host is the first, so a one-host deployment
is the degenerate case and no consumer special-cases it. Extra hosts are for
capacity: two or three now and six or seven at most, all owner-held, kept
uniform by a fleet repository that sets them up outside Freeside, so Freeside
asks for no step per host of its own. An execution host is never a second
daemon. The daemon keeps every durable record, every forge credential,
import, publication, and credential probes, and none of them ever moves to
a host. The one exception is the check of a sign-in a host itself holds,
which can run only there (Host states, below). Every agent role's cordoned
launch may run on any eligible host, and so may a judgment call (Placement,
below; revision 155;
[cordoned hosts note](../devlog/2026-11-25-0151-cordoned-runs-on-hosts.md);
[cordon every role](../devlog/2026-12-09-0934-cordon-every-role.md);
[every role on any host](../devlog/2026-12-10-1220-place-every-role-on-any-host.md)).
[`docs/spikes/cordoned-shared-host.md`](spikes/cordoned-shared-host.md) (#3596)
measured this design on the Mac mini with stand-ins for the daemon's launch: no
real agent CLI, provider token, or check has run on an extra host yet.

**What a host is trusted with.** Each launch's provider credential while the
launch lives; what the launch's role reads; each role's prompt; and the
host's own report of a run's end and of a cordoned check's verdict. What a role reads is
the task's source and its operator input files for a writer or a check; the
repository, the task, its files, and its research for a specifier; the
research questions for
a researcher; the candidate, its verification evidence, the task's
attachments, and the trusted-base instructions for a reviewer; and a judgment
call's allowlisted fields (revision 155). The token travels with each launch
and reaches the run's supervisor on an inherited pipe, as it does on the
daemon's host, never through a login shell a run can rewrite. **What Freeside
never puts on an extra host:** a stored provider credential, a GitHub
credential, the App key, or daemon state, all of which stay on the daemon's
host. A Codex launch's access-only credential file travels with its launch as
a Claude token does and is removed when its run ends, so no host holds a
Codex store or a refresh token; whether a run's commands can read that file
is unmeasured (#4394), and a host lost mid-run keeps it until the host is
recovered or the file expires. The one provider credential a host stores is
one Freeside doesn't put there: the Antigravity sign-in the owner makes at
that host's console, held until #4394 reports and a cordoned launch passes
conformance (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
Sign-In the CLI Holds). A host still holds other credentials: the owner's own
sit on the run account, behind the cordon's denials (Cordoned Runs).

**Who is inside a host's trust.** The owner's unconfined sessions on the run
account, and anything else that runs as that account outside the cordon: any
of them can reach the program that starts runs. That includes code a run
plants for them, such as a shell startup file an unconfined session later
sources, and what an uncordoned run starts outside the rule file (Cordoned
Runs; Section [14](#14-risks)). A cordoned run itself is not: it can't reach
that program, and the host's proof shows it (#3623). Nothing that runs as the
run account can replace that program: the fleet repository installs it where
the run account can't write. A host must run the daemon's launcher build, the
hash of the host launcher's source closure (revision 159, revising revision
137's rule that matched the exact daemon build, which had replaced revision
116's runner protocol version): a host stays eligible across daemon changes
outside that closure, while any change inside it still closes the host to new
launches until the fleet updates it, and the fleet updates a host only once it
holds no launch, so its runs drain first. A run whose end the daemon can't read
from a host on another launcher build is recovered as a returning host's runs
are (A host lost mid-run, below). The configuration
a run was admitted under authorizes its launch, and nothing else launches it.
Once an unattended cordoned run has started, the passed proof of the
configuration its host runs now authorizes reading its end: exporting it, or
ending it as its records say or as lost. The admitted configuration's own
proof must still stand, and a run whose host has no current proof waits,
unless it is stopped or its host declared lost (revision 144, #3855).

**What the daemon trusts from a host.** Nothing new at any gate. Everything a
host returns is untrusted input, validated on the daemon's host by the gate
that checks it today: an export and a check's artifacts by import and the
verifier, as every export is; a specification and a research report by the
specification stage's validation; review findings by review's validation;
and a judgment answer by its site's schema and authority contract (revision
155). Adjudication of findings is itself a judgment call, so its answer may
come from a host too, the one that returned the findings included, and only
its schema and ceiling check are the daemon's. Validation can't tell an
honest output from a well-formed dishonest one: a host can return a clean
review of a candidate that deserved findings, or an answer anywhere inside
its site's bounds. So
what a host returns is trusted as far as the host is, as its report of a
run's end and of a verdict already is (Section [14](#14-risks)).

**Enrollment.** The operator names each host to the daemon once; there is no
pairing ceremony. A launch sent to the wrong machine would hand over a
provider token, so the daemon sends a launch only to a host it has
authenticated, and nothing the run account can read lets anything on it pose
as the host or as the daemon; what runs on the account and reaches the program
that starts runs is inside the host's trust (above). Section
[5.9](#59-durability-effectively-once)'s host key doesn't apply to a host that
only runs cordoned launches. How the daemon reaches a host is mechanism,
recorded in the note.

**Placement.** Admission chooses the host in the launch transaction. Every
role's cordoned launch and every cordoned check goes to any eligible host,
with no preference for the daemon's host (revision 155, replacing revision
150's rule that specification, research, and review stay there). Writing,
remediation, and their checks go first to the host that holds the task's
worktree, then to the least loaded. The specifier, the researcher, the
reviewer, and the shadow reviewer use no writer's worktree, so they go to the
least loaded eligible host. No rule separates a review from its candidate's
writers: a reviewer may run on the host that wrote the candidate (Section
[7](#7-review-policy)). A run whose project has the Simulator or
desktop-control setting goes only to a host that offers it, and those
settings cover writers and checks only (Cordoned Runs). A call launch may go
to any eligible host too, and falls back to the daemon's host, which runs a
call outside the cordon as it does today and so needs none of the conditions
below (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency),
Roles and Launch Shapes). Every warded launch stays on the daemon's host.
Import, publication, and credential probes are the daemon's own work and are
never placed; the check of a host's own sign-in is the one that runs on its
host (Host states, below). A host is eligible
when its current proof covers the launch's class, which for a call on an
extra host is the cordoned class, it has a desktop session, it
is reachable, it runs the daemon's launcher build, and it has room under its
cordoned count and its pressure hold (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Machine Capacity);
a call launch takes no place in the count, and is cordoned work for every
other condition here and under Host states. Two more conditions close a host
to one kind of launch and leave it open to the rest: a launch whose harness
keeps its sign-in on the host needs a current sign-in there, and a call
launch needs the host's current proof to show its harness's administrator
policy file absent (Host states, below).
Hosts carry no capability labels or tool probes: the fleet repository keeps
them uniform, and every run's record names its host (Section
[8](#8-observability-and-optimization-telemetry)).

**Conformance per host.** Each host takes the full suite at its start, after
its configuration changes, and on the doctor schedule, in its desktop session,
where the keychain probe can run, and the pre-job probe before each job it
serves. The daemon records each pass bound to the host and its configuration,
with a proof generation per host; a pass on one host admits nothing on
another, and a failed or superseded pass closes admission on that host alone.
Doctor reports every host's record and state.

**Host states.** Four states make a host ineligible: no desktop session, no
reach from the daemon, a failed or lapsed proof, and a build other than the
daemon's. Each raises one `advisory` `system_health` item (Section
[4](#4-the-attention-model)) that names the host and clears itself when the
state ends, and new launches go to other hosts; one host's trouble never stops
admission on another. Missing or lapsed screen-recording and accessibility
approvals, or a run account that doesn't hold the console, make a host
ineligible for desktop-control work. Two more states close a host to one kind
of launch only (revision 155): a missing or lapsed Antigravity sign-in closes
it to Antigravity launches, and an administrator policy file for a harness
closes it to that harness's call launches. Either leaves the host eligible
for everything else, and doctor reports both. A launch that either leaves
with no eligible host waits under a visible hold that names why, except a
call, which runs on the daemon's host. The check of a host's sign-in is the
one credential check that runs on an extra host, because the sign-in never
leaves it; it uses only the CLI's supported interfaces and reads no
credential (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
Sign-In the CLI Holds). A host that holds either approval stays
closed to cordoned work until its own proof shows that such work is kept from
them, and to Simulator-only work whatever its proof (Cordoned Runs). The
daemon's host never honors the setting, so it runs no cordoned work while the
program that starts runs there holds either; no proof lifts that. Freeside asks
for no step per run. A person is needed at a host's console for four things,
which are fleet setup and which these states show. macOS requires three:
logging the run account in after every restart, since a host with no desktop
session runs nothing; the two approvals, once per host and again whenever the
signing identity or identifier of the program that starts runs changes; and a
screen-capture prompt that macOS repeats on its own schedule (inferred, not
measured, #3596 item 4). The fourth is the owner's Antigravity sign-in on
each host that is to run that harness, made again when it lapses; how long
one lasts is unmeasured (#4394).

**A host lost mid-run.** While the daemon can't reach a host that holds a
launch, the attempt stays requested or failed (Section
[5.9](#59-durability-effectively-once)), its identity lease and its place in
the host's count stay held, and the host's item names its launches. A
returning host is recovered run by run: a run whose end the host shows is
exported as usual, and everything else is ended, shown gone, and lost, with
the ordinary `execution_failure` card offering the retry. A specification,
research, or review launch a lost host holds is recovered the same way: its
stage waits, and its outputs are accepted only from a run whose end the
returning host shows. A call launch is the exception: it holds no lease and
no place, so a call whose host is lost fails like any failed call and its
site returns its fail-safe (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Roles and Launch
Shapes; revision 155). The operator may
declare the host lost, or a host on another build, whose runs the daemon can't
read either, which fails every attempt on it, releases their leases and
places, and refuses the host until it shows that no run of the daemon's is
alive there and no Simulator device a lost run marked remains, and no other
that started running during it still runs. A stopped device without the
run's prefix can't be told from the owner's, so it isn't covered. Declaring a
host lost is the operator's accepted exception to the single-writer rule: a
writer may still be running on that host, so the declaration names the
identities it held for rotation at the vendor. No other path starts a second
writer under an identity whose first writer may still be alive. That is what
stays rejected about automatic failover of a running launch, and about ending
a run lost when its host is unreachable: a network fault at the daemon's host
would duplicate every running writer. The re-run of an invocation the daemon
lost to its own restart or a forced update starts only after that loss is
proven, so it is a new attempt, not failover (Section
[5.9](#59-durability-effectively-once); revision 116; not built yet, tracker
#3113). A sleeping machine is an unreachable host; a host keeps itself awake
while it holds a launch.

**Warded launches stay on the daemon's host.** Revision 94's design for wards
on another host, a dial-out runner with pairing, a token volume per host with
its per-host confirmation, and control-plane injection, leaves the plan body;
it stays in [the history](history/decisions.md#revision-94-execution-hosts) and the
[execution-hosts note](../devlog/2026-10-22-1042-execution-hosts.md). A
warded launch runs on the daemon's host until a later revision specifies
otherwise (#3636). The Linux desktop, which would run wards, waits
with it, and so does any host the owner does not physically hold (#3421).

**When the first extra host runs.** The approval rule no longer holds back the
first cordoned run on an extra host (tracker #3619): #3623 keeps the program
that starts runs from every cordoned run and refuses a cordoned launch while
that program holds either approval, as Host states requires, and #3602 lifts
that refusal for a host whose current proof shows that its cordoned runs are
kept from the approvals. #3600 and #3603 have added the denials
of the owner's files on `agent` that the spike found readable.

### 5.8 Control-Plane Trust

The following are control-plane content:

- workflow configuration;
- prompts and policy;
- egress and trust profiles;
- verification recipes;
- materiality rules; and
- vendor auto-loaded instructions.

Freeside loads every class only from an approved default-branch commit,
except host vendor instructions and image policy, the part of policy that
holds ward-mode recipe approval and the registry set (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Golden Agent and
Project Images; revisions 137 and 160). For cordoned verification, whether or
not a project has a project image, merging to the default branch is recipe
approval: the daemon reads the recipe from the daemon-observed default-branch
commit that anchors each cycle (the cycle base, or the audited default-branch
tip for a handoff merge check); a recorded digest counts while a stored project
(enabled or not) or a flag-composed daemon's served project names that
repository and branch, satisfying storage-level evidence and proof gates across
those projects (as any stored project's explicitly approved recipe does) and
engine verification gates only for a cordoned cycle of that repository and
branch (revision 160). Every
running stage snapshots the trusted configuration digests. Copies inside an
agent workspace are untrusted data.

Host vendor instructions are the narrow second trust class. At admission,
Freeside follows the configured operator-host path and snapshots the exact
regular-file bytes it reaches. The final path may be a symlink. It records
their content digest as a role distinct from the stage prompt and stores the
bytes in the artifact closure. A path that is genuinely missing records
explicit absence. A dangling, unreadable, non-regular, unstable, or oversized
source fails admission. The live host path is never mounted. Materialization
re-verifies the recorded digest. Ward then places only the admitted file (or an
empty overlay for admitted absence), read-only, at a fixed staging mount
outside the workspace.

Image policy is the other exception. It is trusted policy in the
operator's host configuration, not in any repository, governing ward-mode
recipe approval, project-image builds and caches, and registry allowlists
(revision 160). Two reviewed changes
may change it: the operator's own edit, and an approved image-policy
adoption card (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), project-image upkeep). The card is narrow. It
covers one repository, and it proposes only the exact recipe digest,
registry hosts, or Swift manifest digests bound to a recorded policy-class
or Swift-manifest-class refusal for that repository, as re-derived from the
tree at the refusal's tip. A host must also meet Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)'s registry
criterion: a public package registry, consumed read-only; admitting any
other authority stays a `provider_web_read` decision. A card records only
what its own refusal names, so a stale one, whose refusal no longer matches
the tip or a newer refusal superseded, can't record anything else. The
daemon records an approved adoption in its own store and never edits the
operator's configuration. A repository's recipe approval and registry set
are the operator's plus that repository's adoptions, for the builder and
for writer egress alike.

The pinned Claude CLI keeps instructions, executable configuration, and session
data together under `CLAUDE_CONFIG_DIR`. So Phase 1A never mounts a shared
identity directory there. For each gate-mediated launch, ward creates a fresh,
clean config-root volume with exactly two pre-created empty mountpoint
directories, `projects/` and `session-env/`. Before the credential enters and
before any writer process exists, a networkless, credential-free observer
verifies the complete root manifest, including ownership, modes, entry types,
and the absence of unknown entries, links, or special files, then records its
digest and binding in the open ward journal. If observation fails, the launch
is refused. The config root is mounted read-only, and that holds even against
root in the writer.

Only two nested paths are writable. A `projects/` continuity volume is created
for one invocation, mounted at `$CLAUDE_CONFIG_DIR/projects`, and never reused
by another invocation. A fresh per-launch scratch volume is mounted at
`$CLAUDE_CONFIG_DIR/session-env` and never carried to a later launch. No other
config path is writable. Both surfaces are untrusted activity. The continuity
volume exists only because an exact same-invocation resume needs the provider
transcript, and the scratch volume carries the shell initialization that
process needs.

Ward creates every state volume under an opaque identity that is never reused,
and it refuses a pre-existing or ambiguous object. A credential-free observer
proves the continuity volume empty before its invocation's first launch, and
proves each scratch volume empty before its sole launch. It then journals their
runtime fingerprints, lifecycle bindings, exact mount targets, and expected
options.

The trusted build cache (Section [6](#6-verification), Trusted Build Caches)
is neither continuity nor a state volume. The daemon builds it from merged
commits, no invocation writes it, and a seeded writer receives it read-only
and works in its own copy, which ends with the room, so nothing crosses from
one invocation to another through it. In a seeded writer, the cache's
read-only source joins the mounts the inspection below matches.

Immediately before every writer start, runtime inspection must match three
things:

- The journalled root, continuity, and scratch fingerprints.
- The exact source objects, targets, and read-only or read-write options.
- The absence of any extra mount.

Resume permits the bound continuity volume's contents, now untrusted, but
re-verifies that it is the same invocation object. Any of these fails closed
before the credential is delivered: pre-existence, substitution, unexpected
initial scratch or continuity contents, an uninspectable object, or any
mismatch.

Every gate-mediated launch uses the pinned CLI's `--safe-mode`. That flag
disables user and project instructions, hooks, plugins, MCP configuration,
skills, commands, agents, styles, workflows, themes, and keybindings. It keeps
the image-owned administrator policy at
`/etc/claude-code/managed-settings.json`. Separately, ward mounts a
digest-bound instruction bundle read-only and passes it explicitly with
`--append-system-prompt-file`. That bundle deterministically composes the
admitted host instruction (including explicit absence) with the repository
vendor instructions resolved from the exact trusted base. The composition
preserves their path scopes and precedence. Ward journals the bundle's source
digests, composition version, and result digest before launch. Instruction
files the agent modifies stay candidate diff content; they are always
risk-flagged and never launch authority.

New Claude invocations deliver the complete rendered stage prompt as user
input through stdin. Ward seeds its immutable UTF-8 bytes, bounded at 1 MiB,
into a separate owned volume. A credential-free, networkless observer proves
the single root-owned, mode-0400 regular file and its digest before the writer
exists. The prelaunch journal binds that digest and the volume fingerprint;
the writer mounts the volume read-only outside the workspace. Its root
launcher opens stdin before dropping privileges. This does not promote the
stage prompt into the separate vendor instruction bundle or system role.

Delivery mode is part of the durable stage intent. Recovery refuses an intent
whose mode the daemon no longer launches and never silently reinterprets it as
the current one. A new attempt needs its own ordinary
authorization and identity; changing transport does not itself authorize retry.

An initial launch uses a daemon-generated UUID, supplied with `--session-id` and
journalled before the process is created. Provider resume is a separate
ward-owned launch generation in the same invocation. Ward proves the predecessor
absent while keeping the credential lease and fence. It supplies a fresh
verified config root, fresh `session-env` scratch, and a freshly materialized
instruction bundle. It remounts only that invocation's `projects/` continuity.
Then it starts `--fork-session --resume <exact-predecessor-id> --session-id
<journalled-successor-id>`. Ambient `--continue`, a non-forking resume, an
unjournalled session ID, cross-invocation continuity, and a second process while
the predecessor may still exist are all forbidden.

The fork is what makes this work. On an ordinary resume, the pinned CLI kept the
predecessor's system prompt. A fork accepted the fresh explicit bundle and still
preserved conversation continuity.

Resume is bound to one selection (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)) as well as to one invocation. A
Section [4](#4-the-attention-model) alternate-agent retry defaults to a fresh invocation with no
continuity remount, and the Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes) operating modes do not relax this. The
adapter decides whether a successor selection may remount a predecessor's
continuity volume. It decides over the two selections' process facts: adapter
build, session format, launch, and, where the harness binds them, the
session-bound route and model facts. A different adapter is always a fresh
invocation. Missing expected session state is a typed failure, never a silently
created session. That comparison is its own tracked unit (#873), and #408
merges after it.

A replay of an already-journalled launch adopts or reaps that exact process; it
never substitutes a resume or starts a duplicate. A resume generation fails
closed when its predecessor-absence proof, bindings, or prepared volumes cannot
be reconciled. Once each launch is absent, ward deletes its clean root and
scratch volumes. After terminal invocation capture, it also deletes the
continuity volume before close. If cleanup fails, the journal stays open for
recovery. A CLI process the agent itself spawns inside the writer is untrusted
agent activity, not a gate-mediated launch, and the export gates bound its
effects.

A cordoned launch (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned Runs;
revision 134) has no volumes, so the volume and mount proofs above don't
apply to it as written. It keeps what they protect, as requirements its
launch unit meets and proves (#3466): a fresh configuration directory per
invocation that Freeside owns, never the owner's or a shared one;
`--safe-mode` with the same digest-bound instruction bundle and stage prompt;
a journalled session ID; and no second process while a predecessor may still
exist. Unlike the ward's read-only root, the run can write its configuration
directory, so nothing in it is trusted after the launch. `--safe-mode` keeps
loading the administrator policy, which on a host is that machine's, not an
image's; how a cordoned launch binds or excludes that file is #3466's
to settle, as #1424 is for call launches.

This topology is an empirical contract with the pinned CLI. Before a CLI
version change may enter the image, the exact image must pass these probes:
minimal-writable-state, workspace/config poison, exact-resume, fresh-invocation
isolation, crash-matrix, and live-race. Under `subscription_injected`
(Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)), once a revision lifts its hold (revision 103),
two more: CA trust (the
CLI accepts the per-run CA through its additive trust variable and pins no
provider certificate) and placeholder acceptance (the CLI starts, parses, and
sends the placeholder as its token, on every host and path it uses).

Under `subscription_injected`, held design (revision 103), the run's proxy
is the credential holder and the provider's TLS peer. That adds no
principal: the daemon process already holds every identity's token but
Antigravity's, which only its CLI holds and which injection can never carry
(Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
Sign-In the CLI Holds), refreshes Codex tokens on the host, composes
every prompt, and reads every transcript, so a compromised proxy is the
compromised daemon host of Section [5.2](#52-the-daemon-and-its-supervisor),
not a new one. What it adds is the daemon's HTTP stack parsing bytes the
writer sends, which the opaque tunnel never did. The contract unit bounds
that surface: header, body, and connection limits; hop-by-hop headers
stripped and no forwarding headers added; the websocket upgrade Codex uses
and the event streams both CLIs read carried through without
interpretation; one HTTP version negotiated with the provider on purpose. It
also changes who may reach the proxy: today's listener binds every interface
and admits by the run's subnet, which holds nothing; a terminating listener
holds the token, so it admits only the run's own network, with the subnets
of concurrent runs proven distinct. The per-run
CA key is trusted by one writer whose only route is that proxy and is
discarded at teardown.

**Reviewer-instruction edits are advisory, never launch authority.** The
gauntlet detects every reviewer-instruction path mechanically, including
`AGENTS.md` at any depth, `AGENTS.override.md`, `.codex/**`, and their peers.
That detection is a mandatory minimum: a profile can widen it but never narrow
it. A detected edit lifts as an advisory finding (revision 42). It never blocks
publication and never carries a waiver. The publisher surfaces it in a PR-body
section of its own that candidate prose cannot forge.

Review independence does not rest on a block. The implementing agent and the
Freeside-invoked reviewer both compose their instructions from the exact trusted
base, so the candidate's copy cannot govern its own review. For Antigravity
the candidate's files could run, not only instruct, because its CLI executes
a workspace's hooks and MCP servers; so its launch removes them from the tree
it reviews, and the advisory detection stays (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
Sign-In the CLI Holds). A merged edit
governs later runs, and the human merge gate, reading the surfaced advisory, is
the judgment point for that. Automation-control follows the trust profile
(Section [5.5](#55-the-ci-trust-boundary)). Every other control-plane category
is publish-blocking and non-waivable on the paths the profile protects
(Section [3.1](#31-autonomy-inside-the-ward)); the owner decides which paths
those are at profile review.

### 5.9 Durability: Effectively Once

| System | Authority |
| --- | --- |
| GitHub | Source, issues, PRs, reviews, checks, and merge |
| SQLite | Workflow state, decisions, attempts, events, routing, conversations, and audit |
| Artifact store | Immutable inputs and outputs |
| Replica store (`portable`) | Encrypted recovery frontier, atomic remote head, and active-epoch fencing |
| Providers | Transient session state |
| Repository documentation | Promoted decisions |

Every external action uses inbox/outbox discipline. Committed workflow
decisions survive restart. Deterministic identities, reconciliation, and
bounded retry make external effects converge on one intended result. Anything
that cannot be safely retried waits for me.

Administrative workflow closure is durable authority separate from slot
release and provider termination. It binds the admitted start ordinal and
authenticated run membership. Restart retires its pending work and decisions;
it never reconstructs approval from an expired card. Engine dispatch claims
serialize with live closure after engine preparation. A claim that wins may
finish downstream preparation and launch; closure does not revoke it.
Claimed work and dispatched effects retain authenticated results and resource
observations as history only. An unresolved external outcome stays unresolved,
and observation may not dispatch a repair or another effect. Closure never
releases execution capacity before its existing release condition.

A task Stop commits its exact decoded command, immutable receipt and result
revision, and daemon-derived task fence in one client-visible transaction.
The fence captures task/project identity, sync epoch, current start ordinal
(zero before any start), and all owned run/campaign memberships. It covers
outstanding work and forbids continuation and descendants, rather than naming
only the newest displayed run. Separate valid command IDs for the same target
share the fence and do not repeat provider cancellation or reset failure.
A fresh request after a sync-epoch change creates a fresh fence; old-epoch
confirmation cannot establish current quiescence. New acknowledgements for
old-epoch fences fail. Replaying a command returns its original receipt/revision
after restart or acknowledgement; changed input or another command kind under
that ID fails.

Cancellation and completion/publication order at durable boundaries. A
publication committed before the fence remains history. Runtime consumers
must check the fence when admitting work, committing successor invocation
intents, and authorizing publication. Work that finishes after the fence keeps
its evidence but cannot authorize publication. On restart, reconcile all
owned executions and fence further launches before acknowledging quiescence.
An unresponsive provider or partially stopped child stays requested or failed.

One logical control plane has a stable `control_plane_id`, and one or more
enrolled hosts with distinct host identities. Exactly one host is active: a
single global seat of authority. Execution hosts (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution Hosts)
run cordoned launches under that seat and never hold it, and enrolling one is
not activation (revisions 94 and 137). GitHub App private keys stay per-machine
credentials; the logical identity does not turn them into shared secrets. A
standby may verify replica and takeover readiness but serves no authoritative
work. It does not process inbox or restored outbox work, run agents, mutate
workflow state, or execute external effects.

**Enrolled host identity is cryptographically backed.** Reviewed at revision 35:
no host identity is persisted yet, so this is a forward requirement, not a
migration; the replica and epoch contract (#265) builds on it. An execution
host that only runs cordoned launches isn't an enrolled host in this sense
and carries no such key: the daemon
authenticates it before each launch by the means its unit settles (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution Hosts;
revision 137, replacing revision 94's `runner` role). An enrolled host record carries a stable identifier and a host
public key. The private key stays in platform protected
storage. The host proves it holds that key when it authenticates to
infrastructure services (a future relay connector, portable-store provisioning,
health attestation). Purpose-specific credentials derive from that identity or
sit beside it. No single omnipotent machine key exists, and the host key never
becomes application authority: device pairing (Section [5.14](#514-client-synchronization-and-conversations)) and GitHub App
keys stay their own credentials. This is recorded now because inventing a
second notion of "machine" after installations exist would be the expensive
retrofit.

Freeside has two operating modes:

- **`standalone` is the default, zero-configuration mode.** Local SQLite and
  artifacts are the durable frontier, the active epoch is implicit, and the
  operator contract permits one machine only. Running copied standalone state
  as the same principal on two machines is out of contract, like copying a
  GitHub App PEM. If that machine and its backup are both lost, the disaster
  floor is forge reconstruction with human re-adjudication.
- **`portable` is required before a second enrolled host may activate.** A
  conforming remote store holds the durability frontier in one remote head, and
  that head's conditional writes also carry the active host identity and epoch.
  Portable-mode fencing applies only after the activation ceremony below
  completes. Standalone does not pretend to fence a second copy it cannot
  observe.

Portable mode, host enrollment, and the ceremony below are Phase 2 work
(Section [11](#11-roadmap-build-order-and-coordination), revision 46); Phase 1 runs standalone.

Portable mode is enabled only by a completed ceremony:

1. provision independently revocable store credentials for each enrolled host;
2. wrap the control-plane data key separately for every enrolled standby, and
   create the offline recovery wrap that Section [5.10](#510-coherent-backup-encrypted-checkpoints) requires;
3. create a complete seed checkpoint and start the local append-only journal at
   the same transaction boundary, then upload and verify that checkpoint and
   every blob it references while standalone work continues;
4. quiesce authoritative local mutations, flush and verify the journal delta
   and its blob closure, then conditionally create the remote head in
   `activating` state with the complete frontier, the initial active host, and
   the initial active epoch; and
5. pass `freesided doctor` takeover-readiness checks from every enrolled
   standby, then conditionally change that same head to `portable` and resume
   authoritative work.

Until the final cutover, the control plane stays fully functional in
`standalone`. The cutover pauses acknowledged mutations until step 5 succeeds
or the candidate activation is conditionally marked abandoned. On failure,
standalone resumes from its intact local frontier. Failure never leaves a
partly fenced portable state, and no standby may activate from an `activating`
or abandoned head.

In portable mode, lease expiry is never authority. A host becomes active only by
conditionally rewriting the observed remote head to advance its active epoch and
name its own enrolled host identity. Every external effect requires that head's
current host identity and epoch. It also requires a remotely durable intent
whose referenced artifacts have reached the head's durability frontier. If the
store cannot acknowledge that frontier or validate the host and epoch, portable
external effects stop.

A stale host that returns becomes passive before it may inspect or process
restored outbox work. Starting an agent invocation counts as an external effect.
So after takeover, the successor does not start a replacement while the prior
invocation may still be running. It first cancels that invocation or proves it
ended. Then it records its adoption disposition.

A re-run after a restart or a forced update (Section
[5.2](#52-the-daemon-and-its-supervisor); revision 116; not built yet, tracker
#3113) keeps the same order on one host: it starts only after the lost
invocation is proven ended, so the single-writer rule holds. Re-runs count
against a durable limit that survives restarts, and past it the ordinary
`execution_failure` card appears (Section [4](#4-the-attention-model)). A
cancellation for a forced update doesn't count toward the limit, because
routine updates would otherwise exhaust it for healthy work.

Epoch fencing and credential fencing solve different problems. Ordinary
failover uses the active epoch and does not rotate GitHub credentials. Deleting
a lost or compromised host's App key stops new App authentication with that
key. When the whole installation must be fenced at once, Freeside suspends the
installation. Exclusion becomes terminal only after every outstanding
installation token expires or is explicitly revoked. Revocation cannot undo an
effect already caused with copied credentials.

The active host is the only writer, so registration bindings and pending
installation intents need no principal-wide mutation lease or binding-set
version. Instead, a pending envelope binds to `active_epoch` and a
monotonically increasing `durable_intent_revision`. The active host serializes
changes in its local transaction. It publishes the resulting intent to the
portable frontier before it redirects or produces any external effect. It
rejects an envelope from another epoch or a superseded revision.

**Every build reads what earlier builds stored** (revision 116; it doesn't
hold yet, tracker #3113). A build reads everything an earlier build stored, to
resume work and to show history. The reverse isn't promised: an older build
need not read what a newer one wrote. A stored format that must change is
migrated, and the reader for the old format isn't dropped. This answers #854's
gating question: yes. #854 is the first known gap, and tracker #3113 carries
the proof.

Kill-before and kill-after tests are permanent.

### 5.10 Coherent Backup: Encrypted Checkpoints

Local artifact commits follow this order:

`blob → verify digest → fsync → atomic rename → referencing database row`

A missing referenced blob fails closed. Orphans are garbage-collected according
to retention policy.

**Restore points are complete checkpoints:**

`BackupCheckpoint {checkpoint_id, sync_epoch, server_revision,
sqlite_snapshot_digest, artifact_manifest_digest, timestamps}`

- Write the completion marker last.
- Restore only from completed checkpoints.
- Verify every digest before unattended work resumes.
- Issue a new `sync_epoch` after rollback.

Portable replication adds four object classes around that checkpoint:

- periodic complete encrypted checkpoints;
- an encrypted append-only journal that records every committed transaction
  after the selected checkpoint;
- encrypted content-addressed blobs for every referenced artifact and workspace
  capture; and
- one conditional-write remote head that names the checkpoint, journal
  frontier, active host, active epoch, and complete content-addressed blob
  closure.

`RemoteHead {control_plane_id, mode, active_host_id, active_epoch,
checkpoint_id, journal_frontier, blob_closure_digest}`

Only `mode: portable` grants portable authority. `activating` and abandoned
heads are recovery evidence, not fencing or activation authority.

The head advances atomically, and only after every referenced object is durably
acknowledged. So a conversation message, decision, workflow transition, or
other result presented as committed or completed must be recoverable by another
enrolled host. An external effect in portable mode follows the same rule: its
intent and every referenced artifact reach the head's durability frontier
before it executes. This extends the Section [5.9](#59-durability-effectively-once) outbox discipline rather than
bypassing it.

The replica store contract is capability-based:

- strong read-after-write and overwrite consistency for control objects;
- conditional destination writes sufficient for remote-head compare-and-swap;
- immutable content-addressed objects;
- persisted-write acknowledgment;
- independently revocable per-host credentials with bounded, observable
  revocation; the conformance suite proves that both control-object and
  data-object operations reject a revoked credential before recovery resumes;
- declared, bounded object and metadata sizes that fit Freeside's objects; and
- no caching or sync layer in front of mutable control objects.

Every portable backend passes the same multi-client conformance suite.
Cloudflare R2 through its direct S3 API is the first reference backend because
it offers the required consistency and conditional `PutObject`; neither R2 nor
S3 compatibility is an architectural assumption. A filesystem target is always
valid for standalone backup and testing. It is portable only after the full
suite passes for the exact filesystem and mount configuration. Consumer sync
folders such as iCloud Drive and Dropbox are categorically ineligible.

The availability trade is deliberate: while the replica store is unavailable,
portable external effects stop rather than risk an unfenced effect. The
integrity trust is equally explicit. The head arbitrates which host activates,
and it names the frontier a takeover restores. So the replica backend sits
inside the authority trust boundary for host activation and for frontier
currency (the Section [5.1](#51-overview) scoped exception).

A backend that equivocates over heads can misdirect activation. It can also
serve an older, internally consistent head, which rolls back the restored
frontier and loses or repeats already-committed work, effect intents included.
The conformance suite probes this trust but cannot eliminate it. Checkpoint
encryption keeps workflow content unreadable to the backend, and
content-addressing binds what a named frontier contains, never which head is
current.

Takeover restores a complete frontier; there is no partial mode:

- **Graceful handoff:** the active host stops new work. It cancels or waits for
  every in-flight workspace writer and proves each one ended. It flushes the
  journal, performs one normalized workspace capture, then uploads and verifies
  the resulting frontier. One conditional head write then both names that
  frontier and names the successor host while advancing the active epoch,
  transferring the seat atomically. The successor restores the resulting head
  and records explicit adoption events for in-flight attempts. An attempt whose
  writer committed a terminal result reconciles that result. In particular, a
  canceled invocation stays terminal and is never restarted or resumed;
  continuing it requires a new attempt seeded from the recovered workspace as
  untrusted input.
- **Crash takeover:** the successor conditionally rewrites the remote head to
  name itself and advance the active epoch while keeping the last complete
  frontier. It restores that frontier, records the same adoption events, proves
  or waits for any prior agent invocation to end, and reconciles from there.
  The workspace recovery point is the last successful daemon-side push. Workers
  hold no GitHub write credential, and crash mode performs no ad hoc capture.
  So every unexported change from an in-flight invocation may be lost. Periodic
  or per-turn workspace capture is not yet in contract. Losing the replica
  store itself falls back to forge reconstruction and human re-adjudication,
  not to a partial database or artifact restore.

Workspace capture uses one mechanism: a normalized, content-addressed export
that reuses the gauntlet handoff machinery, excludes credentials and trusted
`.git` state, and restores only as untrusted workspace input. Tier 1, one
capture during graceful handoff, is contractual. Periodic and per-turn capture
tiers are an evolution of trigger policy over the same mechanism. Revisit them
only after real handoffs measure capture cost and show that the loss window
since the last successful daemon-side push is unacceptable.

**Confidentiality is policy:**

`BackupPolicy {encryption_mode, key_id, destination,
retention_by_artifact_class, last_completed_checkpoint, last_restore_test}`

- Remote checkpoints are encrypted.
- Journals, artifact blobs, and workspace captures are encrypted with the
  control-plane data key before remote upload. Content addresses still identify
  verified plaintext; the remote objects hold only ciphertext.
- Encryption keys live outside agent environments.
- Backup credentials are never mounted into workspaces.
- Each enrolled host gets its own host-specific wrap of the control-plane data
  key. An operator-held recovery wrap stays offline and outside every daemon
  host, so retiring the last healthy host does not destroy the only recovery
  path.
- Retiring, losing, or compromising a host first revokes that host's replica
  credential. Portable effects stay stopped until three things happen: the
  store rejects that credential on both control and data paths, a remaining
  host selects and verifies the trusted frontier, and one head compare-and-swap
  establishes the new epoch. Then the control-plane data key and the remaining
  host wraps rotate. Revocation prevents future access; it cannot erase
  ciphertext or keys a compromised host already copied.
- GitHub App private keys are per-machine credentials under Section [10](#10-operations-and-onboarding) and are
  excluded, as are provider credentials, unless a stronger recovery design
  encrypts them separately. So recovery may require reauthentication; copying a
  key from another machine is not a recovery mechanism.
- Raw transcripts have shorter retention than decisions, approved
  specifications, and audit events.
- `freesided doctor` checks checkpoint age, encryption state, artifact closure,
  and restore-test age.

Encrypted backup is required before unattended mode uses a private repository
with remote replication. A local-only development checkpoint may come first.

### 5.11 GitHub Integration: Reconciliation plus Intake

Freeside reconciles each active GitHub resource independently with conditional
requests. Intake scanners discover new work with overlapping scans and
idempotent identities. Webhooks wait until Phase 2 and are added only if
latency becomes a problem.

Confirmed task cancellation releases the bound WIP episode without closing an
existing PR or erasing publication and completion history. A late result stays
recorded against its producing episode; it cannot release a newer episode,
including a retry in the same campaign. An ordinary submission milestone
cannot reopen an abandoned task. Explicit re-admission checks the configured
`budgets.run_wip_cap` and records the new start in one transaction. Missing or
invalid policy refuses re-admission. A cancellation fence forbids re-admission;
neither submission nor restart clears it.

Confirmed operator completion and confirmed delete (Section
[4](#4-the-attention-model), Core Records) release the episode's WIP the same
way. A manually completed task is never re-admitted, like a stopped one,
whether or not a cancellation fenced it.
After either outcome, the daemon keeps watching the task's bound PR for
completion facts only: a later merge still records GitHub's completion of
the bound work unit, which tasks that depend on the issue read, changes no
WIP, and leaves the task finished or hidden as the operator left it. A confirmed delete also moves the
issue's intake occurrence to a terminal `released` state and frees its intake
key in the same transaction, so the open labeled issue can start a new task
with no concurrent writer. What re-intake does while the deleted task's own
PR for the issue is still open, and so its claim stands, is #4639's to
settle.

#### The Specification Comment

When the daemon accepts the specification of a task bound to an issue, it
posts a rendering of that specification as one comment on the issue, and it
keeps that one comment current by editing it as the task moves on. The engine
runs this effect (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry));
no agent requests it, and the specifier holds no GitHub credential. The comment
is a visibility aid and the unit's claim, not a record. The daemon ledger is
the record. The comment grants nothing: no intake path, reconciliation, or
gate reads it, on the Section [5.17](#517-follow-up-issue-filing) rule that
markers in issue content carry zero authority. It still puts the
specification in force where a reader of the issue or the pull request can
find it, it tells hand-run sessions the issue is taken, and the text outlives
the daemon's store. Not yet built: #1433 through #1439 build the comment, and
#1738 teaches `trackercollect` to count its claim.

- **Trigger.** The daemon accepting and screening a specification for a task
  bound to an issue, under either `gates.spec_approval` setting. The first
  acceptance creates the comment. Each later state edits it: the acceptance of
  a revised specification, a human approve decision on the `spec_approval`
  item, and the release below. So screened agent text reaches the issue
  before a person has read it, and with the gate off a person may never read
  it first (Section [14](#14-risks)). Drafts, discussion turns,
  request-changes decisions, and specifier iterations that end without an
  accepted specification change nothing. The transaction that accepts the
  specification, records the approval, or records the task's terminal state
  records the comment's intent beside its other effects, so a crash cannot
  lose it. Neither the approval nor the implementation run waits for the
  post.
- **Target.** The daemon selects the target from the task's intake binding: an
  `issue_subject` specification source, which only label intake creates, keyed
  by project, canonical repository ID, and issue number (Section
  [5.12](#512-workflow-definition-initiators-and-artifacts)). No agent output,
  proposal, or client field names or changes the target. A client task's Source
  issue link is descriptive and is never a comment target, so an unbound task
  posts nothing. The daemon reads the target issue before the create, under
  the same narrowed token. A missing, transferred, or locked issue, or a number
  that resolves to a pull request, ends the effect with no post.
- **Posted text.** The specifier's output gains an optional **public plan**: a
  Markdown field, bounded at 8 KiB, written for readers of the issue. It says
  what will be built, the approach, and what is out of scope. It quotes no
  research and no owner answers. The specification's summary and body are
  never posted. Both address the owner and the implementer, both may quote
  daemon-fetched research, the research report, and owner answers, and a
  body at its 64 KiB bound fills a GitHub comment by itself. The specification
  artifact is minted at normal sensitivity, and so is the public plan; a
  sensitivity value or public label grants nothing (Section
  [5.15](#515-evidence-and-images)). The screen alone makes the public plan
  postable, and it is public as soon as the specification is accepted. The
  specification digest covers the body alone. So for a task bound to an
  issue, the daemon stores the public plan as its own digest-addressed
  artifact under either gate setting. With the gate on, the `spec_approval`
  card carries it as a labeled agent claim, and since a decision binds exactly
  the digests its card renders (Section [4](#4-the-attention-model)), the
  approval binds the public plan bytes the comment shows. For an unbound task
  the daemon discards the field and attaches no claim. What posts is the
  daemon's deterministic rendering of those bytes inside the frame. The card's
  primary layer says that the daemon posts the public plan to the bound issue
  without waiting for the decision when the repository's trust profile allows
  it, and that approving marks the comment approved, and it shows the public
  plan or says that only the daemon's frame will show (Section
  [9](#9-comprehension)). The field changes the specifier's prompt, so that
  prompt gets a new digest (Section
  [5.4](#54-credential-modes-egress-profiles-and-concurrency)). Output admitted
  under an older prompt has no public plan.
- **Frame and screen.** The daemon writes the comment's frame: a fixed notice
  of the comment's state, the task ID, the specification digest, the public
  plan digest or a statement that there is none, the claim, and a statement
  that the comment is a rendering that grants nothing. The notice names one of
  four states: produced and waiting for a person's approval; approved by a
  person; started without approval because the project's policy turns the
  gate off; or released because the task ended, naming its merged pull
  request when it has one. The
  claim is the work-claim marker with a visible claim line naming the task and
  an expiry line stating none (Claim and release, below). A released comment
  drops the public plan, the claim marker, and both lines, and keeps the rest
  of the frame.
  The public plan renders inside the frame. The daemon screens the public plan
  under the built-in versioned ruleset `github-issue-comment/1`, on the
  Section [5.5](#55-the-ci-trust-boundary) commit-message-screening pattern.
  The ruleset rejects everything `github/1` rejects, and also secrets, control
  and format characters, and reserved Freeside markers, so only the daemon's
  frame can carry a claim marker. It applies the Section
  [5.15](#515-evidence-and-images) v2 rendering rules, with no active link or
  image at all. It also rejects every `@name` token and every line that opens
  with a `/` command, because a webhook bot reads the raw comment body, where
  inert rendering protects nothing. A refusal never echoes the refused text. If
  the implementing unit cannot hold live Markdown inert, the public plan renders
  as escaped text, as recipe v1 does, and the unit records that. The screen is a
  pure function of the stored bytes and the ruleset version. It runs when the
  daemon accepts the specification. Credential-shaped content fails the
  specification, as it does today in the summary and body. Any other refusal
  drops the public plan: the card then carries no public plan claim, and the
  refusal's reason class is recorded. With no public plan, the comment shows
  the frame alone, which contains no agent text, and the card says so. A
  revised specification whose public plan is refused therefore replaces the
  earlier public plan with the frame alone, naming the new specification
  digest, so the issue never shows a plan that is no longer in force. The
  screen runs again before each create or edit under the ruleset version the
  intent recorded. A refusal there, or a recorded version the built-in
  registry has since withdrawn, sends the frame alone, never an earlier plan,
  and records the reason class. A later ruleset version never re-screens a
  posted rendering; only the task's next state replaces it.
- **Identity and record.** A task has one comment, so it has one create
  effect, whose identity is the task ID. Each later state is its own edit
  effect, whose identity is the task ID plus the occurrence that produced the
  state: the accepted specification's attempt, the resolved `spec_approval`
  item, the task's terminal transition, or reconciliation's observation that
  the task's pull request closed. Each is deterministic across replay and
  restart, and a task re-admitted after a terminal state crosses a new
  terminal transition with its own identity. Content digests bind the rendering and never define the
  occurrence, the rule Section
  [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)
  sets for proposals, so approving A, then B, then A again leaves the comment
  naming A. Replaying an occurrence never sends a second create or edit. The
  record lives in the Section [5.9](#59-durability-effectively-once) outbox and
  inbox ledger as intent and outcome kinds for the create and for an edit, the
  way publication records its intent and outcome; it adds no table. Every
  intent precedes dispatch and carries its identity, the target, the comment
  state, the specification digest, the public plan digest or its recorded
  absence, the ruleset version, and the occurrence's place in the task's
  order. The create intent also carries the IDs of the App-authored comments
  already on the issue. An edit intent carries the comment ID the create's
  outcome recorded. Each create attempt durably records a dispatch-started
  marker before it sends the create request. The create's outcome follows the
  response and carries the canonical numeric comment ID and the final state;
  an edit's outcome carries its final state. A boundary that rebuilds the
  record re-derives the target from the task's current intake binding and
  re-checks that the named specification, approval, or terminal transition and
  the digests exist. It never trusts a decoded target, approval bit, or
  comment ID, and it fails closed to no post. Immediately before each edit the
  daemon reads the stored comment and proceeds only when the App's numeric
  identity authored it and it belongs to the target issue.
- **Idempotency, ordering, and crash recovery.** The create checks before it
  creates, and it reconciles after a crash that follows the create. Comment
  effects serialize per issue, so recovery binds at most one outstanding
  create per issue. Recovery looks up the ledgered comment ID first. With none,
  it lists the issue's comments completely. A candidate is a comment that the
  App's numeric identity authored and that is neither in the intent's
  pre-dispatch ID set nor ledgered to another effect. No clock defines a
  candidate. Recovery adopts a single candidate. Text in a comment is a
  rendering hint, never a matching key. With no candidate, a create needs
  evidence that no earlier create committed. Two things are such evidence. No
  attempt has a dispatch-started marker. Or the last attempt ended in a
  recorded response in which GitHub definitively rejected the request before
  creating anything (a 4xx-class refusal). The status class alone is not the
  test. The implementing unit lists the responses that show rejection before
  creation, and a response outside that list is unproven. With such evidence a
  create is safe, and Failure posture below says whether the post retries.
  Every other dispatched attempt is unproven: a 5xx response, an
  unclassifiable or truncated response, a timeout, or a lost response. Its
  create may still commit, or the listing may lag. Recovery waits a policy-set
  settle interval and lists again, and it adopts a candidate that appears. If
  none appears, that is residual ambiguity, never a retry. GitHub offers no
  idempotency key for comment creation, so an empty listing cannot show that
  the create failed. Residual ambiguity is any of three cases: two or more
  candidates, a listing that cannot complete, or an unproven dispatched
  attempt with no candidate after the settle interval. The invariant is that a
  create needs evidence that no earlier create for this effect committed, and
  every other state is residual ambiguity. The build units' fixtures enumerate
  the cases. An edit needs no such evidence. It sends the full rendering of
  the state it carries, so repeating it after a lost response, a timeout, or
  a crash is safe, and it retries within the Section
  [5.9](#59-durability-effectively-once) bounds. An edit never dispatches
  before the create's outcome records the comment ID. A task's edits are
  ordered by its occurrences, and an edit for an older state of that task
  never dispatches after a newer one: once a newer state's intent exists for
  the same task, an older edit that has not completed ends as superseded
  without another call. Another task's effects on the same issue never
  supersede them; they only share the per-issue serialization. A newer edit
  is sent only after the previous call resolved, and after a timeout only once
  the settle interval has passed. A create whose outcome records no comment,
  whether refused, fenced, or ambiguous, leaves the task with no comment the
  daemon can edit, and its later states post nothing.
- **Revised specifications.** A revised specification, from the
  request-changes loop or the `revise_specification` path, is a new state, so
  it edits the task's one comment to name the new specification digest and to
  render its public plan or the frame alone. Once that edit lands, the
  comment names the specification in force, even when a revision returns to
  earlier bytes. Until then, or when the edit is refused (Failure posture),
  the comment still shows the earlier rendering; it never shows a public plan
  the screen refused. Earlier renderings survive only in GitHub's edit history, which is
  GitHub's and not the daemon's record. The daemon never deletes or minimizes
  a comment it posted, and it never edits any comment but the task's own.
- **Claim and release.** The comment is the unit's work claim under
  `docs/coordination.md` (Claiming), which gives its exact spelling. Its frame
  carries the versioned work-claim marker, a claim line that names the task,
  never a branch, and an expiry line stating none: a label-intake task's
  publication branch derives from its publication identity, which exists only
  once a candidate is ready to publish. The claim has no expiry and no branch
  handoff, because a task can run for days before it publishes. It stands
  until the daemon edits the comment to remove the marker, which is its
  release, or until a person deletes the comment; a closed issue needs no
  claim. The daemon releases it when the task reaches a terminal state with no
  open pull request of its own for the issue, whether that pull request
  merged or the task published none, and when reconciliation later finds a
  terminal task's open pull request closed. A confirmed operator completion
  and a confirmed delete are terminal states under this rule. A re-admitted
  task's next state renders the claim again. The marker is a coordination signal for hand-run
  sessions and `trackercollect`. The daemon never reads it, so it grants
  nothing. Which authors' markers count is the coordination protocol's rule:
  the repository's owner, members, and collaborators, and the project's own
  Freeside App, whose marker counts only as this claim. A task whose create
  records no comment holds no claim the daemon can release; an ambiguous
  create may still have posted one (Failure posture).
- **Failure posture.** The comment never blocks or delays implementation or
  publication. A rejection GitHub made before creating anything is either
  transient or definite. A transient one, such as a rate limit, retries within
  the Section [5.9](#59-durability-effectively-once) bounds, and so does an
  attempt that never dispatched. For the create, a 5xx response, an
  unclassifiable or truncated response, a timeout, or a lost response is
  neither, and recovery above handles it. A definite refusal records a
  terminal outcome with its reason class and interrupts no one: the App lacks
  `issues: write`, the target is gone or locked, the repository's trust
  profile does not approve the operation, or the dispatch-time workflow
  recheck below finds drift. A refused edit leaves the comment at its last
  rendering, and the task's next state sends the full rendering again; a
  refused release leaves the claim standing until the issue closes or a person
  deletes the comment. A deleted comment, or one the daemon cannot edit
  because the stored ID no longer resolves to an App-authored comment on the
  target issue, is a definite refusal with its own reason class, and it ends
  the task's comment. The daemon never creates a second comment for the task,
  because a person who deleted the comment made a decision the daemon does not
  undo, and the claim goes with the comment. Task cancellation fences an
  undispatched create like any other effect, but it never fences the release
  edit: a cancelled task whose comment posted, including one that create
  recovery adopts after the cancellation, still gets its release. Only
  residual ambiguity raises a `system_health` item. An ambiguous create may
  have posted a comment, with its claim, that the daemon has no ID for and so
  can never edit or release. The item names the issue and says so, and a
  person who finds such an App-authored comment deletes it to drop the
  claim. Recording residual
  ambiguity records a terminal `ambiguous` outcome in the same step, so no
  further attempt ever follows, never a blind retry. Acknowledge keeps its
  Section [4](#4-the-attention-model) meaning, seen and never resolved, and
  changes nothing about the effect.
- **What the comment sets off.** An issue comment is a fan-out effect, smaller
  than the Section [5.17](#517-follow-up-issue-filing) filing but of the same
  kind, and so is each edit of it. The create notifies the issue's
  subscribers; an edit doesn't. Both start any workflow the repository
  triggers on `issue_comment`, the create with the `created` action and each
  edit with the `edited` action. Those workflows run from the default branch
  with the repository's secrets and can read the comment body, and a comment
  an App authors or edits does start them. Webhook-driven Apps may act on
  commands in the text. Three rules bound this. One comment posts per task,
  each state change is one edit, and rejected `@name` tokens mean the comment
  pings nobody beyond the subscribers. The Section
  [5.5](#55-the-ci-trust-boundary) workflow audit enumerates every workflow
  triggered by `issue_comment`, and the create and its edits are a
  profile-approved operation only when that audit finds none or the reviewing
  human accepted the listed ones (`allow_issue_comment_workflows`). Those
  workflows run from the default branch as it stands at each create or edit,
  not as it stood at profile review. The human accepted their contents, not
  their names. So the audited set records a digest for each listed workflow,
  taken over the workflow file and the local reusable workflows and composite
  actions it uses. Immediately before each create and each edit the daemon
  re-enumerates the `issue_comment` workflows at the current default-branch
  tip, recomputes those digests, and compares both with the audited set. Any
  difference is drift and a definite refusal: an added or removed workflow, or
  an edit to a listed workflow or its local dependencies. A workflow merged
  between that recheck and the call is a residual window of seconds. The
  screen rejects command shapes. Three residuals stay open (Section
  [14](#14-risks)). The digests cover only the files named above. A remote
  action or reusable workflow that a listed workflow names by a mutable ref
  can change with no default-branch commit. A script a listed workflow runs
  from the checkout, or a workflow chained from it by `workflow_run`, can
  change with no digest changing. A webhook-driven App cannot be enumerated,
  whether it reacts to any comment or to a plain phrase with no `@` or `/`,
  such as `recheck`; it sees one screened comment per task and one edit per
  state change. And a comment counts as issue activity, and an edit may as
  well, so either can reset the timers of stale-issue automation, which the
  `issue_comment` audit cannot see.
- **Intake independence.** Label intake reads an issue's number, state, and
  label names. It never reads comments or `issue_comment` events, so the
  daemon's own comment and its edits cannot create a task, relabel an issue,
  or make anything intake-eligible. One path can see the comment: a later
  specifier run on the same issue may receive the issue's comments as
  daemon-fetched research. Research is input and never authority, so the
  comment gains nothing there.

### 5.12 Workflow Definition, Initiators, and Artifacts

The workflow is a Go state machine. YAML supplies policy only. Crash retry and
agent remediation are separate mechanisms. A pipeline DSL waits until Freeside
has three genuinely different workflow shapes.

Task cancellation is a separate workflow input. #1367 defines acceptance,
fence persistence, sync, and daemon-only acknowledgement helpers. #1368 owns
admission, successor, provider/process, and publication enforcement plus
restart reconciliation. #1344 consumes confirmed quiescence to record stopped
lifecycle and release WIP; #1369 owns controls. The daemon's separate runtime
coordinator acknowledges only proven quiescence, including exact native process
group absence. Missing or interrupted ownership evidence keeps WIP held. A
failed acknowledgement retains the fence and may later be confirmed by bound
evidence. Confirmation is final. Operator completion and soft-delete (Section
[4](#4-the-attention-model), Core Records) are workflow inputs too, and on a
task that holds WIP they use this same cancellation path. No request deletes
tasks, PRs, or evidence, changes existing completion facts, or authorizes task
restart. Soft-delete hides a task and removes no record, and an
`operator_completed` fact adds a fact without changing any existing one.

The first valid confirmed acknowledgement records any needed abandonment in
the acknowledgement transaction, bound to the captured start ordinal. Exact
replay changes neither facts nor revision. An explicit uncancelled reattempt
that needs a new slot checks its authenticated policy cap, allocates the
attempt, and records its new run and start in one write; a refusal persists
none of them. A retry that still holds a slot keeps it.

Administrative `freesided abandon` commits three independent outcomes: slot
release, closure of that exact admitted episode, and retirement of its open
cards. A closure-write failure leaves release committed but closure incomplete.
A cleanup failure leaves the closure fence effective. The result reports the
target episode and committed steps; `-episode N` repairs that historical
episode without releasing a newer start. With no admitted start it is a no-op.
Migration does not infer closures from old abandonment facts, whose callers
include Stop and intake; an operator may explicitly repeat abandonment.

An explicit reasoned reattempt may use an authenticated closed episode instead
of a terminal parent. Approved specification, parent/lineage, cancellation,
policy-cap, and execution-admission rules still apply. A specification-only
task without an approved implementation input is ineligible. Ordinary submit,
Resume, automatic retry, and previously accepted decisions cannot reopen the
closed episode. Closure requests no provider cancellation and makes no claim
that a running provider or dispatched forge request has stopped.

Budgeting uses two clocks:

1. **Active compute:** `stage_active_time` applies to each stage attempt;
   `run_active_compute_time` applies to the whole run.
2. **Elapsed deadline:** ends an abandoned workflow.

A run waiting overnight for a reviewer does not consume compute budget.
`review.hard_active_time` counts active review and remediation, not calendar
waiting. Waiting has no threshold of its own (revision 84): a long wait for an
approval, PR checks, or an external review raises no attention item.

```yaml
project:        {repository: freeasinbird/gh-imgup, rein: tight}
initiators:
  - {type: manual}                      # freesided submit --task
  - {type: label, label: "freeside",
     mode: auto_start}                  # explicit, recorded preset override
  - {type: scan, query: stale_prs, schedule: daily, mode: propose}   # Phase 2
specification:  {driver: claude, enabled: true, egress: provider_only,
                 research: daemon_fetched}  # or researcher: adds web search
implementation: {driver: claude, failed_execution_retries: 2,
                 egress: provider_only}
review:
  source: codex_local                   # Freeside-invoked (Section 7)
  continue_while: new_material_findings
  pattern_sweep_after: 2
  low_value_streak_before_attention: 2
  hard_active_time: 8h                  # active review/remediation clock
  hard_round_limit: 25                  # emergency brakes only
  drift_growth_streak_before_attention: 3   # off when unset
  drift_audit_after: 6                  # off when unset
  drift_audit_route: auto               # or park
verification:   {recipe: trusted,
                 commands: [[npm, ci], [npm, run, lint],
                            [npm, run, typecheck], [npm, test]],
                 capture: none}
gates:          {spec_approval: true, before_final_review: true}
budgets:        {stage_active_time: 45m,
                 run_active_compute_time: 4h,
                 run_elapsed_deadline: 7d,
                 max_diff_files: 40}    # cumulative vs base
security:       {credential_mode: subscription_contained}
telemetry:      {shadow_review_rate: 0.2}
```

Additional rules:

- `rein` resolves into digested per-run policy with per-key provenance.
- `specification.research` is `daemon_fetched` or `researcher`. Under
  `daemon_fetched` the specifier's only research is the daemon fetcher's
  allowlisted sources. `researcher` adds research requests, answered by the
  researcher role's report (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)). `daemon_fetched` is the default. Neither value gives the
  specifier web access. `egress` here is the specification launch's profile
  only. It never admits `provider_web_read`, because that section keeps the
  specifier off the web. The research launch always runs under
  `provider_only`, whatever this key selects.
- **Manual initiation uses `freesided submit`.** It registers the task's
  source as a digest-addressed artifact, creates a new task and specification
  run for each deliberate submission, and reserves its implementation identity.
  The CLI saves a submission identity and exact inputs before attempting
  acceptance. Only an explicit manual Retry reuses that identity; neither
  clients nor the CLI automatically resubmit unresolved commands.
  The implementation run starts only after the specification stage accepts
  its specification and, when configured, the operator approves that
  specification's digest. Its result names the source digest and artifact,
  the specification identity and policy, and the reserved implementation
  identity as separate lanes. The approval claim, and
  then the created run, carries the approved implementation specification
  digest.
- **A paired client may submit a task.** The clients are a decision surface
  and also the ordinary way to start work. A `submit_task` command on the
  Section [5.14](#514-client-synchronization-and-conversations) command surface, the second `ClientCommand` type,
  names a project, a source text, an optional operator name (one line of
  at most 60 characters), and optional task lines (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Admitted
  Agents; revision 73). It is the
  same intake path as `freesided submit`, not a parallel one. The daemon
  registers the source as a digest-addressed artifact and creates a new task,
  specification run, reserved implementation run, and campaign, in the
  transaction that records the command result. A fresh `command_id` always
  means new work, even with identical project, source, and name. Content is
  provenance, never evidence that the operator intended a retry. That is the
  default. A `submit_task` may instead ask for duplicate refusal (revision
  154): when an unfinished task in the project already holds the same
  source, the daemon refuses the command with HTTP 409, names that task
  (`unfinished_duplicate`, with its `task_id`), and creates nothing.
  Replaying a command the daemon already accepted still returns its original
  result. Two sources are the same when their text is byte-for-byte
  identical. A deleted task never counts as an unfinished duplicate.
  `freesided submit` already refuses an unfinished duplicate by default.
  The client supplies none of the other immutable run inputs. The daemon
  resolves the project's configured policy and publication metadata for new
  work. Their digests and the submission identity bind the reserved run.
  A manual Retry uses the exact saved command; replay returns its original
  result and revision before resolving current host configuration. New records
  bind device, project, source, the optional name, and any task lines as
  submitted. Changed
  fields under an occupied identity are rejected without a committed effect;
  equivalent JSON formatting is not a changed request. Historical records
  retain their existing device/project/source checks, including name-insensitive
  replay, because they never stored the requested name. Their result bodies,
  revisions, task identities, and approval bindings remain unchanged.
  The daemon records a `bound_pr_merged` work-unit declaration with declared
  paths from the resolved policy and no bound issue; an operator-authored
  declaration stays a CLI input. The command carries no decision envelope.
  Acceptance serializes by submission identity (test 17), and command IDs stay
  unique across command kinds. A revoked device cannot create work.
  Mac and iPhone persist the exact command before sending; failure to save
  prevents sending. Unconfirmed submissions remain separate across dismissal
  and restart, under their owning device and daemon. Restore and reconnect
  never send them. The Tasks screen has a separate Unconfirmed submissions
  view for reviewing saved requests and explicitly choosing Retry. The New
  Task form only composes new work; it never doubles as recovery. Retry
  resolves uncertainty about acceptance; it never restarts execution. A paired
  client learns which projects the daemon accepts client submissions for,
  including projects that have no tasks yet, so a project's first task can come
  from the client composer rather than the host CLI (revision 143). A
  submission may carry
  attachments the client uploaded first, keyed by digest (#2587); the
  composer's upload is #2590.
- **The daemon may submit a maintenance task.** When project-image upkeep
  (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)) meets a refusal that needs a repository repair, the daemon
  submits a task through the same acceptance primitives as `freesided submit`
  and `submit_task`, not a parallel path. The task records a daemon origin in
  place of a device or operator, registers the refusal record as its
  digest-addressed source artifact, binds no issue, and declares
  `bound_pr_merged` completion with declared paths from the resolved policy.
  Its submission identity derives from the refusal record, so a repeated
  refusal never opens a second task. Its specification passes the ordinary
  approval, so no implementation the daemon submits runs before an operator
  approves its specification. This is not a scan initiator (deferred to
  Phase 2): it fires only on a refusal record from the trusted upkeep job
  (revision 98).
- **Client PR metadata describes the implemented outcome.** New client
  submissions freeze the current publication recipe
  (`freeside.client-publication/v3`, Section [5.15](#515-evidence-and-images)),
  commit attribution, and an optional source-issue reference in the publication
  digest before identity reservation. The frozen version is per-submission and
  never rewritten; records that froze v1 keep it and its recovery and replay
  semantics. Omitted recipe fields retain literal operator metadata and its
  historical canonical encoding, approvals and recovery behavior. Unknown
  recipes and mixed literal/derived inputs fail closed. Task naming and name
  refinement never select or rename publication metadata. Exact command replay
  returns its original record before consulting host configuration.
  Only a complete canonical GitHub issue URL supplied as the source may become
  a descriptive Source issue link. Under recipe v1 it supplies no closing
  directive, issue binding or completion authority; client work remains
  `bound_pr_merged` with no bound issue, and the link is never a target for
  the specification comment (Section [5.11](#511-github-integration-reconciliation-plus-intake)). The publication-author workflow
  (Section [5.15](#515-evidence-and-images)) lets the publisher write a `Closes`
  reference, but the trust in that reference depends on its source. The
  daemon-bound `issue_subject` specification source, reached through label
  intake, is a resolution-verified binding; the publisher may close it. A
  client-supplied source URL is not daemon-verified: the client chooses the
  issue number, and `canonicalSourceIssue` accepts any repository's issue
  without asserting issue-closing authority. So a same-repository client-supplied
  source URL yields a policy-approved `Closes` under the default policy, which
  sets the closure flag itself (revision 114), or, when policy keeps the human
  gate on, a `Closes` only when its closure proposal resolves and a person
  approves it (a valid `resolves=false` result yields `Refs`), marked as a
  recommendation,
  and a cross-repository source URL renders the descriptive Source issue link and a
  `Refs` reference at most. In every case the publisher, not any agent prose,
  writes the reference; the `Closes` reference is a closure proposal whose
  approval is recorded by the project's policy actor, or by the `effect_proposal`
  action when policy keeps the human gate on, before the publisher writes it, and
  merging then closes the issue (Section
  [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)).
  Explicit CLI and label-intake prose keep their own contract.
  Recipe v1 deterministically renders the authenticated candidate's public
  account defined in Section [5.15](#515-evidence-and-images). Same-candidate
  retries, restarts, lost-response recovery and drift repair use identical
  inputs and metadata bytes. A newly authorized remediation or feedback
  candidate supplies its own complete account under existing successor rules;
  no queue payload, approval digest, submission identity, branch or bound PR
  is rewritten to insert derived prose. Cancellation still fences publication
  and repair effects.
- **A sketch gets a clarification round before a specification.** A
  submission that leaves the task's outcome, scope, or non-goals unresolved
  is a sketch: an idea, not a work contract, and the usual shape of what a
  client composer produces. The specifier judges that from the source
  itself; length and section headings are not the test. On a sketch, the
  specifier's first turn asks the owner what the task must settle about
  outcome, scope, and non-goals, with a recommendation for each. It uses its
  existing `decisions` form, which the daemon shows as the Section [4](#4-the-attention-model)
  `agent_question` card. It does this before requesting research or writing
  a specification. Answering continues the normal loop through
  `human_feedback`. Stopping ends the specification run with nothing built
  or fetched. A matching task cancellation acknowledgement releases the slot
  atomically; a resolved Stop card or missing artifact alone does not. Until
  native runtime quiescence is proven, the administrative `freesided abandon`
  command remains an explicit release. Legacy Stop now records the task fence;
  it does not itself prove termination. Retryable failures
  keep their slot. A source that settles outcome, scope, and non-goals, whether a
  full document or an unambiguous sentence, keeps the existing rules and may
  receive a specification on the first turn. This is prompt guidance under
  the specifier's output contract, not a new flag, field, or attention type.
  The sanity check is the specification stage; there is no pre-task
  conversation outside a task. (#1329.)
- **Task identity and intake idempotency are separate.** A task receives an
  opaque minted ID at creation. Its deterministic intake key is scoped to the
  project: `(project_id, submission_identity)` for manual submit, or
  `(project_id, repository_id, issue_number)` for label intake. The repository
  ID is the canonical repository identity, not a display name. Register the
  task and its unique intake key in one transactional insert-or-fetch.
  Repeated or concurrent intake of the same key returns the same committed
  task, including its original minted ID. A rollback or crash before commit
  leaves neither a task nor its key registered; replay may mint a new ID and
  commits one pair. Distinct manual submissions have different keys and tasks
  even within one project and with identical source bytes. Historical source
  keys remain readable but are never consulted to reuse work for a new manual
  submission. A separate check-then-insert is insufficient. A confirmed delete
  retires the task's intake key, so the same key can register a new task; the
  deleted task keeps its ID, and its old key stays readable for audit.
- **Production acceptance identity is explicit.** Runs and campaigns retain
  content-addressed IDs that self-certify the bindings approvals rely on;
  the opaque task ID does not replace those bindings. The first manual
  submission
  derives a campaign deterministically from its attempt-1 implementation
  identity, including the saved submission identity. Manual submission Retry
  returns that acceptance unchanged. A deliberate execution retry stays within
  the task and allocates the
  unchanged-specification campaign's next attempt number,
  which only ever increases. It binds the new implementation run to its exact
  terminal parent, the operator's reason, the original source digest, the
  approving specification run, and the unchanged approved specification digest.
  Retrying for operational reasons never requires changing the specification
  bytes. Every attempt, and the specification run that approved it, is a run
  of the one task; the task's identity and name survive the retry, and a
  revised approved specification starts a new campaign under the same task.
  `freesided resume` is different: it targets one exact live run and
  mints no identity, and a terminal run can only continue as a deliberate new
  attempt. This command-level resume is distinct from provider-session resume
  in Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes) and from AttentionItem actions in Section [4](#4-the-attention-model).
- **The task name is stored and has a bounded lifecycle.** An operator heading
  takes precedence and skips the namer. Otherwise the advisory task namer
  (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)) supplies the first name; until a name is
  available, including when inference fails, the task displays its identifier.
  The first produced name is stored, never regenerated on read. When the
  task's first specification is accepted, the specifier's title may replace an
  agent-produced name or the identifier fallback, once. It never replaces an
  operator-provided name, and a revised specification does not rename.
  When the approved body opens with a heading, approval names the task from
  that heading, replacing an identifier or agent name, so a task still on its
  identifier at approval gets its first name there. An issue-backed task (a
  label-intake task, or a submitted task whose text is exactly one issue URL
  in the project's repository) takes its issue's title as its name instead.
  That name replaces the identifier, an agent name, or a specification title
  whenever it lands, before or after approval, so every task for one issue
  carries one name; only an operator name outranks it. Approval freezes every
  other name; subsequent specification revisions and retries do not rename
  the task. After approval, only an explicit operator rename or the issue
  title changes it. Agent-produced names retain producer-labeled claim
  provenance. Names grant no execution, approval, or publication authority.
- **Task name and PR title are separate fields.** Each has its own length
  bound and validation contract; neither supplies the other's identity or
  approval binding. The downstream field contracts define those bounds.
  A task can keep its name as its runs and PRs change. A commit-subject limit
  is not a task-name or PR-title limit.
- `auto_start` is bounded by WIP caps. The conservative default is `propose`.
- Raw findings are immutable. Classification is a versioned annotation.
- Low-confidence materiality enters the Section [7](#7-review-policy) adjudication residue and
  defaults to continued remediation or human attention.
- Neither the classifier nor the Section [7](#7-review-policy) adjudicator can declare a finding
  fixed.
- Artifacts are typed, immutable, and digest-addressed. Approvals bind to their
  digests.
- The stall heartbeat (1B.1) is observed by ward or the daemon and may only
  accelerate a stall notice. It never resets or extends any hard budget, and
  agent output cannot influence it.

### 5.13 Deterministic Components, Judgment Calls, and the Effect Registry

The engine, not an agent, runs deterministic policy jobs:

- verification;
- evidence capture;
- research fetching;
- card facts;
- evidence publication;
- the specification comment (Section [5.11](#511-github-integration-reconciliation-plus-intake)); and
- cleanup.

Agents appear where judgment is the work: specifier, researcher, implementer,
remediator, diagnostic, task namer, triager, publication author, finding classifier, finding
adjudicator (Section [7](#7-review-policy)), drift auditor (Section [7](#7-review-policy)),
attention discussion, reviewer, shadow reviewer, and, later, briefer.
Attention discussion is the explain site that answers a Discuss turn on an
item with a reply for display. Its fail-safe is an empty reply, and each turn is
one call that receives the conversation so far as input, so it fits the call
launch with no saved session. It is not the Section [7](#7-review-policy) re-invocation that a
Discuss response to a `finding_adjudication` item triggers; that is the finding
adjudicator's site and runs on the adjudicator's line.

Each of these is a **role**, and this list is the closed role list of Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency): every role takes its prompt from the lineup, and its selection of
enrollment, model, and effort too unless a narrower selection picks one. A
task line may pick the selection for the
specifier, implementer, remediator, or reviewer of one task, and the
alternate-agent card may pick it for one attempt (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Admitted
Agents; revision 73). Neither picks the researcher's selection, which only the
lineup names (revision 76). The specifier, researcher, implementer,
remediator, reviewer, and shadow reviewer are ward roles. The rest are
wardless roles whose work is the judgment calls below. The researcher has a
lineup line of its own, so it can run a cheaper model than the specifier: a
task line can put one task's specifier on a larger model while its research
stays on the lineup's. Research fetching, above, stays an engine job: the
fetcher still serves allowlisted sources, and the researcher adds web search
beside it (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)).
Verification is an engine job, above, and never a role.

Evidence publication stays on the deterministic-jobs list. Writing the public
pull-request text is the judgment the publication author supplies; publishing it
stays deterministic. The engine still pushes the branch, opens the pull request,
and renders its body; it renders public PR text from a stored, digest-bound
authoring artifact when one exists and from recipe v1 text
(Section [5.15](#515-evidence-and-images)) otherwise. The publication author is a
judgment role (below), distinct from the briefer: the briefer compresses private
evidence for internal comprehension (Section [9](#9-comprehension)), while the
author writes advisory public prose. Neither grants publication authority.

#### Daemon Judgment Calls

The daemon may call a model for judgment where judgment genuinely helps, but an
answer can never do anything by itself. The terminal authority modes are
exhaustive: **annotate**, **propose**, **explain**, and **choose**. Composed
inference inherits its eventual sink. Repetition, starvation, attention
creation, and telemetry reuse all count as sinks. Advisory output, meaning all
explain sites and audit telemetry, lives in an advisory store that policy
evaluation structurally cannot reach. That store stays separate from the
Section [8](#8-observability-and-optimization-telemetry) policy-input telemetry.

Every site belongs to exactly one role, and the role's selection and prompt come
from the lineup (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Roles and Launch Shapes). No site is pinned to a
deployment-wide model binding. No judgment role's line names an Antigravity
enrollment, because a tool-free call would use that harness as a raw
inference backend, which its terms forbid (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
Sign-In the CLI Holds). The role decides who answers and with what
prompt; the site still decides what an answer may do. A lineup line changes
neither a site's authority mode nor its outbound fields, budget, ceilings, or
fail-safe.

A call may run as a **shadow** of another call: the same site and the same
input, under a different selection or prompt that the lineup names on the role's
shadow line. Any selection may shadow any other: another model, another effort
level, or another enrollment and so another harness or provider, from the
primary's lineage or not
(owner decision, revision 65). A shadow line is optional, and the shadow is
admitted like any call. A shadow's output goes only to the advisory store, whatever the site's
authority mode. It never annotates, proposes, or chooses, and nothing reads it
back into the run. This uses the rule above that telemetry reuse is a sink and
adds no authority mode. A shadow must never cost a primary call its answer. So
a shadow's draw on every bound Freeside itself meters is kept apart from its
primary's, and a shadow that cannot be admitted, or whose own allowance is
short, is skipped, never the primary. A shadow line's failure is the shadow's
alone: it never makes its role unbound (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Admission). How each
bound is partitioned is the building unit's to settle (#1429), not this
section's. A vendor's usage pool is outside Freeside's metering: a shadow whose
enrollment shares its primary's usage pool still draws on that pool, and an operator
who wants isolation there names a shadow enrollment on a different usage pool. A shadow sends the site's
allowlisted fields to a second enrollment's route, so the site's sensitivity and
redaction rules bind the shadow's route as they bind the primary's. Label roles compare the two labels with each other and with the
human's eventual decision; prose roles show the operator both outputs on a
sample. This borrows the pattern of the Section [7](#7-review-policy) shadow review and replaces
randomized experiment arms, which are not built (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)). It is a rule
for judgment calls only. The shadow reviewer is a ward role under Section [7](#7-review-policy)'s
own rules, which this leaves unchanged: its findings are recorded and never
routed, and a credible critical or high shadow finding still blocks ready
status.

Every call site carries exactly one per-site authority contract:

1. **Ceiling-bounded annotation** (type case: the finding classifier; the
   Section [7](#7-review-policy) finding adjudicator and drift auditor are the other two). The site
   declares its behavioral lattice and deterministic fallback; which outputs
   reduce work; raw-severity ceilings; second-adjudication rules; cumulative
   bounds on attention, compute, and starvation; and tests for extreme outputs
   and repeated calls. Existing classifier ceilings stay verbatim.
   Monotone-conservative annotation is a stricter subtype.
2. **Advisory-only**: human and advisory-store consumers only. The task namer
   is one such site. Its schema-validated, producer-labeled name is a claim
   for display, never a policy input. The site's budget and fail-safe rules
   apply; unavailable inference leaves the identifier fallback and does not
   block the task's workflow.
3. **Proposal** into the closed effect registry below.
4. **Bounded choice** among daemon-authored options whose worst-case effects
   were independently bounded before the call; cross-vendor driver selection is
   not choosable (standing owner decision). That limits what a model's answer
   may select: no answer ever picks the vendor, adapter, credential, or usage
   pool that runs anything, and an answer picks a selection only where an
   operator's lineup line pairs two selections on one enrollment for the
   purpose: the triager's choice between the specifier's selection and its
   escalated counterpart, which differ only in model and effort (Specifier
   Triage, below; revision 106). An operator naming a vendor's enrollment
   and model on a lineup line, configuration reviewed as a diff, or on a task
   line, an authenticated operator's recorded choice, is a different act and
   does not conflict with it.

Cumulative bounds compose globally: per-site budgets aggregate across sites and
runs under project-level and global windows, attributed to root lineage.
Resetting a bound requires gate-waiver-class authority, never the calling site.

Hard rules: outputs are schema-validated and producer-labeled. Nothing flows
into trust computation, transition legality, or `publish_eligible`. Every site
declares a fail-safe default. "Operable with inference down" means the control
plane stays available and fails safe. Inference-dependent steps pause or degrade
under their declared defaults. They are never promised to complete. Every site
is budgeted, untrusted-input sites carry sampled-audit telemetry, and every site
has a deterministic fake.

A Section [4](#4-the-attention-model) item recommendation is not a fifth authority mode. An
`agent_judgment` recommendation exists only as the schema-validated output of a
site declared here, and it carries that site's immutable invocation and artifact
binding. A `daemon_policy` recommendation binds its content-addressed
deterministic rule and canonical input digest. A `project_policy` recommendation
binds the applied key and resolved-policy digest plus its daemon-authored
application record.

Each authoritative source record commits to the containing item's
decision-surface identity under Section [4](#4-the-attention-model). That identity is the epoch-and-digest
`DecisionSurface` record. Its digest is eligibility-independent,
telemetry-stable, surface-distinguishing, and non-cyclic. The item cannot select
that record.

Creation and reconstruction derive the complete eligible-record set from current
authoritative state and apply Section [4](#4-the-attention-model)'s unique-or-none rule. A separately
supplied item digest grants no authority. Creation and reconstruction reject a
source label without its matching Section [4](#4-the-attention-model) provenance variant. They reject a
stale or foreign source-to-item binding. And they reject any action, reason, or
confidence that differs from the canonical projection rederived from that
authenticated pair.

A `daemon_policy` recommendation is a deterministic card fact like any other.
Proposal cards keep two registers apart: "the proposal requests X" is a daemon
fact from the artifact, while agent cost, safety, and scope assertions are
labeled claims. Section [3.1](#31-autonomy-inside-the-ward)'s "designed judgment points" means human judgment
points.

Daemon-side inference is its own contract, not a reuse of `provider_only`. It
covers outbound field selection (an explicit allowlist per site), input
sensitivity classification, redaction, provider identity, retention, size
limits, and the input digests recorded per call. Driver binding and credential
handling come from the role's admitted selection: the adapter its enrollment's
client kind pins is the driver, proved for the call launch, and the enrollment
is the credential (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Admission). No tools, no workspace, no ward container.
A call may run on any eligible host and falls back to the daemon's host,
which stays able to run every call, so no call waits for the fleet. A call
lost with its host fails like any failed call, and its site returns its
fail-safe. The daemon applies this contract before anything leaves for a host,
and validates the answer a host returns on its own host, as it does every
answer (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Roles and Launch
Shapes; revision 155).

The publication author is a judgment role, not a pinned site. Like the
specifier, implementer, remediator and reviewer, it carries a refinable prompt
and a per-role selection of enrollment, model, and effort through the lineup,
so its prompt and selection are tuned and compared like any other role. It runs
without a workspace, tools or a ward container: it only reads trusted inputs and
emits advisory output. The call reuses the daemon-side inference contract above
for outbound field selection, redaction, sensitivity classification and
retention, but its enrollment, model, and effort come from the lineup, not a
deployment-pinned binding; that requires lineup keys to accept role names, not
only stage names, which is itself a contract change. By owner decision on
2026-09-20, the author ships first on the deployment-pinned `inference.Binding`,
the same interim flag path Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency) describes for the
other judgment calls; #1425 moves it to the lineup with every other judgment
site, and until then nobody can tune the author's selection or prompt per role.
Because it runs without a
ward, it is admitted through a daemon-side judgment admission class, not the
runner and ward-conformance proof the execution roles use: its launch proof is
the admitted inference driver and prompt-package digest. The deterministic fake
and budget cover output handling, but they do not prove the real harness runs
with no tools, which is the whole safety argument for a wardless role. That
no-tools proof is the call launch, which an adapter proves per build in the
stage contract suite; the single Claude driver's hand audit is the one interim
exception (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Admission). This extends
the admitted-agent contract with a wardless judgment class. Revision 64 decided
lineup participation for the publication author; revision 65 decides it for
every other judgment site (the task namer, finding classifier, finding
adjudicator, drift auditor, diagnostic, attention-discussion and briefer
sites): each belongs to a lineup role and shares that admission class. Revision
67 changes only the order the author arrives in, not that end state: it ships on
the pinned binding first, above, and joins the lineup at #1425 with every other
judgment site.

The role comprises two sites, keeping the one-authority-per-site rule: an
**explain** prose site producing the title, body prose describing what the pull
request does, reviewer notes, references to publishable evidence artifacts that
already exist, and a verification-and-review summary; and a **propose** site emitting the
source-issue closure recommendation as a bounded `resolves` flag into the effect
registry below. The propose site is asked only when project policy keeps the
closure human gate on; under the default policy the daemon sets the flag itself
(revision 114). Both belong to the one role and share its refinable prompt and
lineup entry; how each site is told which output shape to produce (for example a
short fixed per-site instruction beside its validator) is a detail for the
building unit. The prose is advisory, like the task namer's claim: schema-validated,
producer-labeled, never a policy input. The role runs once, after the final
clean review (Section [7](#7-review-policy) orders implement, verify, review,
then clean publish), so verification and review outcomes are both inputs; its
output is stored once and digest-bound (Section
[5.15](#515-evidence-and-images)). It reads the source issue, the final diff,
verification and review outcomes, existing publishable evidence artifacts, and
the target repository's pull-request template and its trusted-base composed
instruction snapshot for the changed paths (the nested AGENTS.md and overrides
at every depth, per Section [5.8](#58-control-plane-trust)), not the root file
alone, so authored prose respects rules scoped to the diff. No input that can
flow into public prose may be more restrictive than the publication target's
visibility. Evidence inputs and reference resolution are restricted to current,
policy-approved publishable evidence (`publish_eligible`, Section
[5.15](#515-evidence-and-images)); sensitive or non-publishable evidence is never
an input. A source issue whose repository is less visible than the target (a
private issue under a public target) contributes only its reference, never its
body, and any other cross-visibility input falls back the same way. This closes
the paraphrase path for every input, not just evidence, since the output screen
alone cannot recognize confidential prose the model rewrote. Control-plane inputs (the template
and AGENTS.md) resolve from the trusted base and are digest-bound to it, never
from the candidate head (Section [5.8](#58-control-plane-trust)); a candidate
edit to those files cannot reach the call. Inputs carry a sensitivity class
derived from repository visibility, not hard-coded: the final diff and the
trusted-base template and AGENTS.md take the target repository's tier (normal for
a public repository, sensitive for a private one), the source issue takes its own
repository's tier, and there is no `public` class, which the `SensitivityClass`
contract does not define. Any private summary or credential is excluded from the
outbound field allowlist. The role is budgeted
under the global cumulative bounds, retains its advisory artifact under the
advisory-store retention, carries sampled-audit telemetry, and has a
deterministic fake. When inference is unavailable or the authored text fails
screening, publication falls back to the path's deterministic text and the role
never blocks publication. The role never writes a `Closes` or `Refs` line, skips
CI, or carries a trailer directive; the trusted publisher writes any closing
reference (Section [5.12](#512-workflow-definition-initiators-and-artifacts)).

#### Specifier Triage

The **triager** (revision 106) decides how much model a task's specification
needs, so the deployment can keep a larger model for the work that needs it.
Its one site is a **bounded choice** between two daemon-authored options,
`standard` and `escalated`: the specifier's selection or its escalated
counterpart, the same enrollment with another model and effort (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Admitted Agents). It joins the lineup like every
judgment site. Its prompt carries the criteria for escalating, so they are
control-plane text reviewed as a diff, and a project lineup can replace them.
The deployment's default criteria escalate large contract changes, plan or
architecture changes, and complex UI work, and keep everything else
standard.

- **When it runs.** Once per task, before the specifier's first admission and
  before the router, when the specifier's lineup line carries an escalated
  line and the specifier has no operator line. A later attempt or a
  reattempt of the specification reads the recorded outcome and never calls
  again.
- **What it reads.** An allowlisted set of fields: the task's source issue
  title, body, and labels, or the submitted task text, and the project's
  name. The issue's repository sets the sensitivity class. The input is
  untrusted, so the site carries sampled-audit telemetry.
- **What it answers.** A schema-validated tier and a short reason. The reason
  is advisory, for display only.
- **What it records.** Each task gets one triage record: the answer, or the
  failure or skip that stood in for one (a failed call, an invalid answer, a
  spent budget, or a triager role with no line). It shows on the task's
  timeline with the reason when there is one.
- **What the outcome does.** An escalation writes a triage-sourced specifier
  task line naming the escalated counterpart of the specifier's lineup
  selection and citing the task's triage record; `standard` writes nothing,
  so the specifier runs on its lineup selection. The operator can move the specifier
  with a task-line change while no specification attempt runs. Admission
  re-checks a triage-sourced line against current state: the line names its
  own task, it cites that task's triage record, the record escalated, and
  the line's selection is the escalated counterpart the specifier's current
  lineup line names for the line's enrollment. A line that fails a check is
  refused.
- **Worst case, bounded before the call.** One task's specification runs on
  the escalated model and effort, on the same enrollment and adapter, under the same
  floors and budget as any specification. Its use draws on the pool's shared
  usage windows, so it can bring a window to exhaustion sooner, and tasks
  pinned to that pool then park until the reset as after any quota failure
  (Section [4](#4-the-attention-model)). An issue written to look complex
  buys that and nothing more; the operator accepts this (revision 106).
- **Fail-safe.** Every failure or skip escalates. A failed call must not
  quietly put a complex specification on the smaller model. The cost is
  that a spent budget, or an outage on the triager's own pool, escalates
  every task until it recovers: the budget bounds what the calls spend, not
  how many tasks escalate, and the run of escalated records is visible on
  the timeline. The site has a deterministic fake like every other.

The triager chooses for the specifier only. The implementer, remediator, and
reviewer keep their lineup lines, task lines, and router lines unchanged.

#### The Closed Effect Registry

Agent-requested real-world effects are anything a run, a client proposal
surface, or daemon-side inference asks the daemon to do. They exist only as
typed, digest-addressed proposal artifacts that target a closed registry of
effect kinds. Each kind has a fixed Go type, a trusted constructor, and a gate.
Effects the trusted workflow performs itself (publication, the
specification comment, notifications, installation maintenance) stay
engine-run under Section [5.9](#59-durability-effectively-once) and the
deterministic-jobs list above; they are not proposal-gated. Publishing a pull
request stays ungated on this path; only whether that pull request closes its
source issue depends on an admitted closure proposal (below). Proposals supply
bounded parameters, never event bodies, target identities, or authority.
Targets are daemon-selected context, or a selection among daemon-enumerated
opaque subject handles ("watch PR 42" parses as picking from daemon-enumerated
subjects).

Admission allocates and persists a daemon-generated proposal-instance ID
atomically under a stable admission idempotency key. That key is the canonical
upstream event ID, the client submission-command ID, or, for a proposal emitted
from within a run, the accepted invocation or export identity plus an emission
ordinal. A deliberate repeat gets a new command ID; retrying the same
occurrence keeps it. Semantic content never defines occurrence identity. The
instance ID is the effect identity for idempotence, ledgering, and crash
reconciliation; content digests bind approvals. Instances: `task_proposal`
(existing), follow-up issue filings (Section [5.17](#517-follow-up-issue-filing), 1B.1), proposed watches
(a planned extension that lands with its schedule kind and consumer,
Section [5.16](#516-the-durable-scheduler)), the source-issue closure proposal (1B.1),
and `issue_comment`, a comment on an issue the task is not bound to (below). The
closure proposal carries one bounded parameter, a `resolves` flag; its target is
the daemon-selected source issue, never an agent-supplied identity. Its trusted
constructor sets the flag with its provenance (Section
[5.12](#512-workflow-definition-initiators-and-artifacts)): **verified** for a
daemon-bound `issue_subject` source, or **recommended** and unverified for a
same-repository client-supplied source URL whose issue number the client chose; a
cross-repository source yields no proposal. Under the default policy the daemon
sets `resolves=true` itself and never asks the propose site, so no model
judgment decides whether a closable source closes (revision 114); under the
human gate the propose site supplies the flag. At publication, under the default
policy, a **verified** proposal and a **recommended** proposal both get a
recorded approval from the project's policy actor, binding the same fields a
human approval binds today: the
proposal artifact digest, the publication identity, the candidate head, the base
ref, and the base SHA; admission alone never authorizes a close, and the policy
approval is a recorded approval, not admission. The approval authorizes a
`Closes` only for a `resolves=true` proposal, so a valid `resolves=false` result
(which only the propose site under the human gate, or a proposal stored before
revision 114, can carry) finalizes `Refs` with no close (the flag rule below).
The human `effect_proposal`
decision (Section [4](#4-the-attention-model)) applies only when project policy
keeps the human gate on (the card exists only then or for a fallback); the card
then shows the provenance, so a person approves a verified close and a recommendation
as what each is. Because the proposal
artifact is head-independent, the approval binds the exact publication identity
and candidate head as well: a feedback or remediation successor with a new head
(Section [5.15](#515-evidence-and-images)) supersedes any prior approval, so an
approval never authorizes a close on a changed candidate that may no longer
resolve the issue. On approval the publisher writes the `Closes` line, and
merging the candidate then closes the issue; it fails safe to no close. Gates
read resolved policy; rein is not a security dial.

An `issue_comment` proposal comments on an issue the task is not bound to,
such as the open issue that already tracks a finding (Section
[7](#7-review-policy), Finding Adjudication). Its target is a selection among
daemon-enumerated issue handles, never an issue the agent names. Its one
parameter is the comment body, screened under the specification comment's
ruleset (Section [5.11](#511-github-integration-reconciliation-plus-intake)),
which rejects mentions and command shapes, because the comment notifies the
target issue's subscribers. It dispatches on the follow-up filer's intent
ledger (Section [5.17](#517-follow-up-issue-filing)) under the filing caps,
and its crash recovery follows the specification comment's create rule. It
dispatches without a card when `gates.issue_comment` resolves off (Section
[3.2](#32-the-interruption-budget)). On either path it needs the
`issue_comment` set of the issue-automation audit accepted (Section
[5.5](#55-the-ci-trust-boundary)), as the specification comment does; without
that acceptance the comment is a definite refusal, never a card, and the
refusal is recorded beside the finding's deferred disposition. A comment on
the issue the task is bound to is not this kind and takes no
`gates.issue_comment` key.

### 5.14 Client Synchronization and Conversations

#### Authority and Consistency

The active daemon is the sole authority. In portable mode, activation restores
conversations, decisions, workflow state, and artifact references from one
remote durability frontier before the successor serves clients. Client
databases are disposable read caches. The synchronization contract guarantees:

- transactional consistency in the daemon;
- optimistic concurrency;
- eventual convergence;
- read-your-write after acknowledgment;
- a cached, read-only view with a freshness banner while the daemon is
  unreachable; and
- no consequential action until the client validates current state.

Task lifecycle is a task-specific display projection: `active`, `completing`,
`deleting`, `finished`, `stopped`, or `abandoned`, with null for unaffected
work that has no run.
Current-episode completion takes precedence; otherwise matching confirmed
cancellation is stopped, explicit current-episode abandonment is abandoned,
and unaffected tasks retain the newest run's display state. A finished run
does not prove task completion or quiescence. A confirmed queued task can be
stopped with no run, position, or lifecycle fact. Active filters and counts
exclude stopped and abandoned tasks; Finished and All retain their history.
Cancellation remains separately visible, including when completion wins.
An `operator_completed` fact counts as current-episode completion here and
displays as `finished`. While an operator completion or delete waits for
teardown (Section [4](#4-the-attention-model), Core Records), the task shows
`completing` or `deleting` ahead of every other state, a GitHub completion
included.

A deleted task, and the runs, cards, deliveries, conversations, and schedules
it owns, leave every projection: bootstrap, lists, and counts. The delete is a
client-visible transaction that invalidates each of them, so a client that
cached one refetches it, gets 404, and drops it. A direct read of any of them
answers 404.

#### Revision, Epoch, and Cache Semantics

The sync resources include `Task` beside `Run`. The computed `TaskTimeline`
groups a task's specification runs, campaigns, and implementation attempts;
`RunTimeline` retains the exact run's events. Both are projections of recorded
history, not new execution identities. Task snapshots and timeline reads obey
the same revision, epoch, and read-transaction guarantees below as run data.
The run timeline's current verification step is the one exception: live
daemon state that is never recorded, shown for display only, null after a
restart, and outside those guarantees.

`ServerState {sync_epoch, revision}`

- Every client-visible transaction increments `revision`.
- A restore or portable-host takeover creates a new `sync_epoch`, which forces
  clients to discard caches.
- **A partial fetch never advances the whole cache.** Clients track
  `last_full_snapshot_revision` separately from
  `highest_observed_server_revision`.
- Every `ResourceSnapshot` carries `as_of_revision` and `entity_version`.
- `/sync/bootstrap` returns one canonical snapshot from one read transaction.
- A revision gap triggers a full bootstrap or a refetch of every potentially
  affected resource.
- A periodic revision heartbeat detects lost invalidations.
- Push and WebSocket improve latency only; correctness does not depend on them.
- A usage observation and its refresh status are client-visible state
  (revision 77). They reach the clients through this revision and heartbeat
  path on their own, never waiting for unrelated task activity, and the manual
  refresh is an ordinary client command. An observation row that feeds a
  client-visible projection, whether this record or the run usage rows behind
  `billable_cost_so_far`, is appended in a client-visible transaction, so the
  append raises the revision. A run's `entity_version` does not move, because
  its spend figure refreshes with `as_of_revision` (#1145).

#### Devices, Commands, and Caches

Pairing uses a short-lived code shown or printed on the daemon host; no display
is assumed. The daemon stores only a credential hash or a device public key,
never reusable plaintext. Devices can be revoked.

Host renewal uses the same ten-minute, single-use minting contract as startup.
It creates another code without extending, overwriting or deleting old code
records, changing existing device credentials or revocation, or advancing the
client revision. Only the running daemon writes the code record; the host CLI
does not open the database. Codes appear only in private host output, never
ordinary logs. Renewal does not submit, approve, revise or resume work.

Device identity is independent of network identity. Tailscale identity is never
Freeside device identity or authorization. Every supported reachability mode
(Section [5.2](#52-the-daemon-and-its-supervisor)) presents the same Freeside device credential to Signet. So a
device that moves between reachability modes keeps its identity and needs no
authorization migration. Pairing and revocation are daemon-owned under every
mode. A managed service may transport pairing, discovery, or rendezvous traffic
(end-to-end protected and unreadable by the transport; Section [5.19](#519-deferred-subsystems-provisional-contracts)), but it
can never enroll an authorized device on its own. A hosted account identity may
prove that a caller is eligible to reach a pairing endpoint; it never confers
application authority. The daemon alone turns a pairing ceremony into a device.

**Device scope** (revision 154; built by #4496; tracker #4499).
Every device has a scope that bounds what its credential may do.
`operator` is the authority every paired device has had. `submit_only`
lets an agent in an external harness, on any machine the owner pairs,
submit tasks and do nothing else.

- **The daemon host fixes the scope.** It is chosen when the pairing code
  is minted on the daemon host and is bound to that code. The pairing
  request can't choose it or raise it.
- **A `submit_only` credential is accepted in two places and nowhere
  else:** the revision read (`GET /sync/revision`) and a `POST /commands`
  carrying `submit_task`. `GET /health` and pairing take no credential, so
  they stay open to it as to any caller that reaches Signet.
- **Everything else refuses it by default.** A route or command kind added
  later refuses it until this plan names it. The refusals include the
  bootstrap read; attention items and their decisions; `stop_task`,
  `complete_task`, `delete_task`, and every other command kind; the device
  list and revocation, its own included; settings; attachment upload and
  download; run transcripts; and conversations. A `submit_task` from it that
  names an attachment is refused. The daemon sends it no notification
  deliveries, because a delivery carries card content.
- **The revision read names each served project's repository**
  (`owner/repo`), so a submit-only client can match a GitHub issue to a
  project without the bootstrap read. Otherwise the read shows a
  `submit_only` device what it shows any device, including unattended
  operation's state and the identifiers of the stops behind it.
- **Scope is rechecked when a command is accepted.** The accepting
  transaction rechecks the device's scope, replay included, so a replay
  never returns a result for a command kind the scope refuses. A device
  paired before scopes existed keeps `operator`. A missing or unrecognized stored scope grants nothing and is
  never read as `operator`.
- **An operator device sees each device's scope** and can revoke a
  `submit_only` device.
- **The owner accepts one residual.** Any process that can read a
  `submit_only` token can submit tasks as that device (Section
  [14](#14-risks)). The storage rule under client caches (below) keeps a
  cordoned run from reading it directly, not from planting code that an
  unconfined session later runs.

Every judgment-bearing mutation is:

`ClientCommand {command_id, device_id, expected_entity_version,
expected_bindings, decision_action_surface_digest?, payload}`

For an attention decision, the daemon derives and persists the exact action
surface presented to that device before accepting the command:

`DecisionActionSurface {device_id, item_decision_surface_digest,
client_capability_digest, actions}`

The record is content-addressed. `item_decision_surface_digest` is the `digest`
of the item's current Section [4](#4-the-attention-model) `DecisionSurface` record. `actions` is the
canonical intersection of the item's requested decisions and a
daemon-registered client-capability contract already bound to the device. A
caller-supplied action list or digest is never authority. Before accepting a
referenced surface, the daemon revalidates the device, the item's current
decision surface, the capability contract, and selected-action membership. This
record is telemetry evidence only: it cannot widen the item's actions or
authorize a command.

A retry returns the original result.

A `stop_task` command carries task ID, project ID, expected sync epoch, and the
observed `TaskSnapshot.entity_version`. It carries no attention item, approval
digest, decision surface, or execution IDs. The credential authenticates the
device, its body ID must match, and active-device authority is rechecked inside
the accepting transaction, including replay. A new request must match the epoch
and carry an `expected_entity_version` between 1 and the current server
revision; that version is the public task projection version, currently the
global server revision, never the private task-row version. A stale epoch or a
version above the current revision returns HTTP 409 with the current task
snapshot and epoch; a prepared Stop is never silently rebound. Unrelated
revision movement no longer rejects a new command, so a Stop lands on a task
whose revision is advancing while an agent runs. Same-ID exact replay precedes
live-target version checks, but never revocation checks.

`complete_task` and `delete_task` carry the same bindings as `stop_task`:
task ID, project ID, expected sync epoch, and the observed
`TaskSnapshot.entity_version`. They follow the same epoch, version,
revocation, and replay rules. Both are operator commands, refused to a
`submit_only` device (Device scope, above).

The immutable Stop receipt includes the cancellation snapshot at acceptance;
task sync exposes subsequent state. Daemon acknowledgements bind the request
ID and target digest, carry an evidence digest and timestamp, and replay
idempotently. A foreign or changed current target rejects the acknowledgement.
Only the runtime producer may attest that every owned execution is quiescent
and future launches are fenced. Clients cannot submit this acknowledgement or
set cancellation state. A separate Stop on a confirmed target returns that
state without restarting cancellation.

Monotonic telemetry, the credential-control surface, and attachment upload sit
outside `ClientCommand`:

- A delivery-opened receipt is an idempotent `PUT` identified by `(item,
  channel, attempt)`.
- The device identity comes only from the credential.
- The receipt records a fact and carries no judgment. It has no version
  precondition, because the delivery may advance from `submitted` to
  `channel_accepted` before the receipt arrives.
- Attachments upload through a digest-addressed endpoint. Retrying converges on
  one artifact by digest (test 10).

Phase 1 has no offline approvals.

**Version skew** (revisions 116 and 117; tracker #3113). An app and a
daemon need not be the same build. An app tolerates additions to the daemon's
responses, a field or an enum member it doesn't know, and an unknown member
never grants what a known one would. The daemon advertises the features it
serves on `/health`, and an app offers no control for a feature the daemon
doesn't list. The daemon states a compatibility floor that moves only when a
change breaks older apps. An app below the floor refuses to work and prompts
for an update; every other app keeps working. The daemon never refuses a
client on version: strict command decoding and digest-bound decisions stay as
they are, and they, not matching versions, keep a stale app from doing harm.
An app whose level is above the daemon's level likewise prompts for a
daemon update, since an app's minimum daemon level is its own level.
Tolerance and the feature list are built (#1266), and so is the floor
(#3109); a different contract digest alone is never a reason to refuse.

Client caches are part of the threat model:

- metadata uses platform-protected storage;
- only device credentials use Keychain;
- on a Mac, a `submit_only` credential is kept only in the login keychain,
  never in a file, an argument, or the environment, because cordoned runs
  share the run account and the cordon denies them the login keychain
  (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
  Cordoned Runs, denial 1; revision 154);
- high-sensitivity attachments are not cached long-term by default;
- epoch changes evict caches; and
- revocation prevents future access but cannot erase content already cached.
  Freeside must not imply remote wipe.

#### Conversations and Discuss

Conversations are Freeside domain objects:

- `Conversation`;
- `Message`, with a daemon-assigned sequence; and
- `AgentInvocation`, bound to explicit input IDs.

Messages are immutable; a correction is a new message. Phase 1 synchronizes one
whole conversation snapshot at a time. Text lives in SQLite. Attachments live
in the artifact store by digest.

Discuss commits this transaction:

`append message → record item version and bindings → supersede or transition →
write AgentInvocationRequested outbox intent with invocation_id → record
command result → increment revision`

Recovery accepts exactly one invocation result and never advances the workflow
twice.

On agent completion, Freeside finalizes and fsyncs blobs, then commits the
message, transition, and replacement item in one SQLite transaction. A failed
transaction leaves only harmless orphan blobs. Live streaming of a discussion
reply waits until Phase 3. A read-only live view of a running stage's writer
or reviewer, and steering a running writer with a message, come forward
under Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
Writer Outcome Authority (revisions 132, 137, and 152).

Workflow closure consumes an unstarted discussion intent and returns its
conversation to idle without inventing an answer. A previously claimed,
authenticated reply may append once as history. It neither advances the
closed decision's version nor causes a new invocation, even if card cleanup
has not finished.

#### Permanent Phase 1A Sync and Device Tests

1. Resolving on one device produces a conflict on a second device.
2. An offline device submitting against a superseded version is rejected and
   receives the replacement item.
3. If every notification is missed, foreground refresh reconstructs the inbox.
4. Retrying a `command_id` after losing the HTTP response returns the committed
   result.
5. If discuss commits and the daemon dies before invocation, recovery produces
   exactly one accepted invocation result and never advances twice.
6. An agent response that arrives while both clients are closed is later
   retrieved by both as the same ordered thread.
7. Two concurrent discuss commands against one item version produce one winner
   and no second accepted result.
8. After daemon restore or portable-host takeover, a new epoch makes clients
   discard newer cursors and bootstrap.
9. A late notification for a resolved item deep-links to canonical state and
   exposes no stale action.
10. Retrying an attachment or message produces one artifact and one message.
11. A partial entity refetch does not mark the whole cache current.
12. A conversation-status change reaches a client that has already fetched
    beyond that conversation sequence.
13. An expired or consumed pairing code cannot create a device.
14. Simultaneous pairing attempts with one code create one device.
15. A revoked device cannot submit a prepared but uncommitted command.
16. Retrying a previously recorded command after revocation may return its
    recorded result but causes no new side effect.
17. Two concurrent distinct `submit_task` commands carrying identical inputs
    create distinct tasks, specification runs, reserved implementation runs,
    and campaigns. When both ask for duplicate refusal, only one is
    accepted; the other returns HTTP 409 naming the first one's task and
    creates nothing. Concurrent delivery of one saved command returns its
    original result and revision, without another invocation. Manual Retry
    after lost response and restart uses the saved command; if no attempt
    committed, it may make the first commit. Changed request fields fail closed.
    Client restore never sends automatically, keeps distinct pending commands,
    checks device/daemon ownership, and refuses sending when persistence fails.

### 5.15 Evidence and Images

Four machine-enforced rules govern evidence:

1. **Capture belongs to the verifier.** The trusted recipe defines capture.
   Credential-free, network-free rooms capture “before” at the base SHA and
   “after” at the candidate. Agent workspaces do not load capture skills.
   Clean-room capture is the pixel-side secret mitigation. Text scanning cannot
   inspect pixels; OCR waits until Phase 2. A cordoned check (Section
   [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
   Verification; revisions 137 and 150) captures in-process renders only,
   never a Simulator, a window, or the screen, and a writer's own
   screenshots are for the agent, never evidence. A check's artifacts are
   verifier artifacts under the same publication policy as any other, and
   the class shows through the producing invocation's admission. Its room is
   credential-free but neither clean nor networkless, because it runs as a
   host's run account with the host's network: a check can render what it
   can read, such as the pasteboard or another process's environment, into
   an image text scanning can't inspect (Section [14](#14-risks)).
2. **Every artifact carries provenance:**

   `Provenance {producer_class: verifier | agent | daemon,
   producer_invocation_id, source_head_sha, verification_recipe_digest?,
   sensitivity_class, publish_eligible}`

   Only verifier or daemon artifacts produced under an approved recipe may
   enter `evidence_snapshot`. Agent images appear only as labeled claims.
   Agent-generated opaque files are never uploaded to GitHub automatically.
   Trusted policy computes `publish_eligible`; the agent never supplies it. A
   remediation head invalidates evidence from an earlier head unless the
   artifact is explicitly head-independent. The publisher verifies head binding
   before it publishes.
3. **The daemon treats images as opaque blobs.** It validates magic bytes,
   type, and size only. Server code never decodes an image; clients and GitHub
   render it.
4. **EvidencePublisher owns publication.** It lives in git/publish and follows
   effectively-once discipline through stable publication identities,
   check-before-create, and deterministic PR-section markers. The identity
   derives the default head branch; an operator may declare an exact branch
   to meet the repository convention. The durable intent binds that name
   before dispatch, and retries cannot change it. The identity derives from
   content and names neither the daemon nor the App, so two daemons that
   publish the same candidate for one repository to the same head branch
   converge on one PR. Section
   [10](#10-operations-and-onboarding) prevents that: `prod` runs without a
   driver during a deputy run (paused; revision 125, Stage 1 of tracker
   #3201), so it
   never publishes then, and the
   operator never runs one work unit in both while either has it active.
   The publisher waits for 1B because the first repository is deliberately
   non-UI (Section [11](#11-roadmap-build-order-and-coordination)). Phase 1A
   ships the artifact schema, provenance enforcement, and client rendering; 1B
   adds external publication with the first evidence-bearing workflow.

Client recipe v1 consumes `.freeside-evidence/publication.md`, declared by the
launcher as `freeside.publication`: agent-produced, current invocation, normal
sensitivity, head-independent, and without a source-head value. Its opening
`# Outcome title` line supplies one trimmed title within 256 UTF-8 bytes; its
nonempty remaining paragraphs describe the entire implemented scope, limits,
and uncertainty. The full artifact is bounded at 8 KiB. The separate
`freeside.summary` channel remains sensitive and never supplies public fallback.

The daemon requires exactly one inline Markdown claim with matching digest
and launcher-shaped provenance from the authenticated current export/import.
Existing run, specification, candidate-head and authorization bindings remain
necessary; a public label or sensitivity value grants no authority. Missing,
duplicate, malformed, foreign, artifact-only or non-public claims hold
publication with an actionable reason. Outdated admitted prompt packages need
new public-output instructions under a new digest, never replacement bytes
under an admitted digest. An immutable metadata failure cannot be repaired by
reconciling the same import. Recovery uses the existing paired-device
`stop_task` command on `POST /commands`, binding the task/project IDs, current
task snapshot version and sync epoch. After confirmed cancellation and any
needed prompt-package admission, submit a fresh task with a new command ID.
The hold remains inspect-only: its card's Stop would resolve the card without
cancelling implementation work. Existing PRs remain intact and must be inspected
and dispositioned before replacement work is submitted. This requirement does
not apply to literal records; it adds no same-task retry authority.

Before rendering, screen the full artifact and source link for supported secret
patterns, control/format characters, closing/automation directives and reserved
publisher headings/markers. Refusals never echo the rejected text. Escape prose
as inert text under **Agent-reported implementation (claim)**, with producer
and digest provenance. Preserve the original private artifact without
truncation or upload authority. The composed body must fit the publisher's
existing budget and retain daemon-owned Verification, advisories, scope
decisions and the final identity marker. Reported checks
remain claims; only authenticated daemon report bytes establish verified
results. No new inference call, evidence-snapshot entry or trust bit is added.

Recipe `freeside.client-publication/v2` adds an authoring pass without changing
v1, whose rendering stays frozen; a later rendering change needs another
version. The publication-author role (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)) runs
once, after the final clean review, since Section [7](#7-review-policy) orders
implement, verify, review, then clean publish; so verification and review
outcomes are both inputs. By owner decision on 2026-09-20, the role ships first
on the deployment-pinned `inference.Binding` and joins the lineup at #1425, the
same interim Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)
records; the fallback below already covers an unset binding, since the role is
then unavailable and the engine renders recipe v1. The engine stores the
authored artifact once, binds it
by digest, and re-renders the public text from that stored artifact on every
retry, restart and drift repair; it is never regenerated. When the role is
unavailable or its output fails screening, the engine falls back to v1 rendering
from the client's `.freeside-evidence/publication.md` claim, and the role never
blocks publication. v2 is the client-side rendering of the author's output;
label-initiated publication uses the same author role under its own intake
contract, with that path's deterministic text as its fallback rather than the
client claim. That contract is recipe `freeside.intake-publication/v1`: a new
label-initiated run freezes it beside that literal text, and a label record
frozen before it keeps its literal text.

Recipes `freeside.client-publication/v3` and `freeside.intake-publication/v2`
(revision 115) render the same screened prose with no producer line, evidence
list or artifact digest after it; the digest stays on the stored authoring
artifact. New client commands freeze v3 and new label-initiated runs freeze
intake v2, while every record keeps the recipe it froze. With the footer gone,
the publisher's Verification section labels the prose: it says Freeside ran
only the checks listed there and the rest of the description is its author's
account.

The publisher, not the author, writes the issue reference. It writes `Closes`
only from an approved closure proposal (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)
effect registry), which binds the proposal digest. The approval comes from the
project's policy actor for both provenances, or from the `effect_proposal` action
when project policy keeps the human gate on: a label-intake `issue_subject`
source is a verified close, and a same-repository client-supplied source URL is a
recommendation, marked as such on the proposal and, when project policy keeps the
human gate on, on the `effect_proposal` card. The PR body's Source Issue section
carries the same plain `Closes` line for both provenances, because the pull
request's readers are the target repository's maintainers. A cross-repository source URL,
or any failure to admit or approve the closure proposal or resolve its metadata,
yields `Refs` or the descriptive Source issue link and no close. A prose-screening
failure is independent: it falls the body back to v1 rendering but still carries an
approved publisher-written `Closes`, so an explain-site formatting fault never
suppresses a close already approved. On approval the publisher writes the `Closes`
line and merging then closes the issue; admission alone never writes a close.

Publication (opening the PR) stays ungated, and under the default policy the PR
opens mergeable with `Closes`: the daemon sets a resolving flag without asking
the propose site, and the policy actor approves it, verified or recommended
(revision 114). The propose site supplies the flag only under the human gate,
where a valid `resolves=false` result finalizes `Refs`, and a
`daemon_fallback` proposal (the durable resolve-false proposal the engine
records when the closure site or its admission fails) has the publisher write
`Refs` or the descriptive link. A proposal stored before revision 114 keeps its
behavior: a default-policy site answer publishes by its stored flag, and a
default-policy `daemon_fallback` may raise a non-blocking attention item that
surfaces the missed close for a person to close manually after the fact; the
item never writes `Closes` itself. No default-policy path holds the merge. The draft-or-required-check hold survives only for a project
whose policy keeps the human gate on: because reviewing and merging happen on
GitHub (Section [2](#2-goals-and-non-goals)), an internal readiness signal alone
would not stop a direct merge, so that project opens the PR as a draft or gates
it by a required check until its closure question is explicitly resolved
(attention item, PR held), and a human cannot merge a body carrying only `Refs`
and recreate the missing-close outcome (the mechanism, draft or check, is the
publisher's). A closable source always has a durable closure proposal to resolve,
so failure never silently releases a gate nor blocks indefinitely. Resolving the
proposal finalizes the reference: an approved `resolves` proposal has the
publisher write `Closes`, while a fallback, declined, or otherwise unset-flag
proposal finalizes the `Refs` or descriptive link with no close. Approval never
writes `Closes` for a proposal whose flag is unset. A PR with no closable source
is unaffected.

v2 renders the authored body as GitHub-Flavored Markdown, not the escaped
`<pre>` block v1 uses, but only through a screen at least as strict as v1's.
Closing and automation directives are stopped by rejection, not rendering:
GitHub reads a close keyword from the body source, so the screen rejects the
same closing and automation directives, secrets, control and format characters,
and reserved publisher headings and markers that `screenPublicationText` rejects
today, and refused input is never rendered. Rendering safety is a separate
concern: because live Markdown drops v1's escaping, the screen also neutralizes
every issue and pull-request cross-reference, bare-URL, commit-reference and
`@`-mention autolink and renders raw HTML inert, so rendered prose can never
create a spurious cross-reference, a mention or backreference ping, or an active
link or image the author invented. Links and images resolve only to existing
publishable evidence artifacts (policy-approved, `publish_eligible`); the author
references them and captures or hosts nothing. This screen answers revision 63's refutation findings, which showed
agent text escaping a Markdown code span and blank lines, backticks, links,
images and closing HTML escaping a producer block: v2 keeps every such construct
inert or rejected. If the implementing unit cannot specify a screen that holds
links, images, mentions, raw HTML and directives inert, v2 keeps the authored
prose inert exactly as v1 does and records that.

The publisher still owns Verification, advisories, scope decisions and the
final identity marker (`publish.ValidateCandidateBody`), and reported checks
remain claims. Verification is written for the target repository's reviewer:
each command Freeside ran at the head, the independent review's outcome, and
each declined or deferred finding with its recorded reason, labeled as claims.
For a project with no CI, it also says that no independent check ran (Section
[5.5](#55-the-ci-trust-boundary); revision 137).
These publisher sections are not frozen by recipe, so a change to them applies
to every record the publisher next converges. The implementer continues to write the v1 claim
as the deterministic fallback; v2 layers the authoring role over it and adds no
client-supplied trust bit.

A failed post-publication feedback invocation may offer the existing `retry`
action only when its accepted return-command ancestry, failure outcome and exact
retained inputs authenticate. A new command creates one new invocation in the
same run; command replay returns its recorded result. Retry does not revise
scope, policy, approvals, input artifacts or the original failure.

The first completed feedback export seals a successor publication cycle. Its
predecessor ready item and PR binding remain immutable. The new candidate gets
fresh trusted verification and independent review, with rounds continuing above
the predecessor review and within the existing run-wide bound. Remediation stays
inside that cycle. Publication updates only the same owned open PR, using an
exact expected-old-head Git lease and separate update authority. A missing,
closed, foreign or changed resource blocks the effect. Interrupted updates may
converge on the exact successor head and identity without creating a replacement
PR. Each cycle records its own ready binding; current projections and merge
observation derive the latest authenticated head while retaining historical
records. A completed work unit cannot start another cycle.

Rechecking a completed publication cycle may publish that same candidate after
fresh verification and review. If an original or successor cycle's recheck
needs remediation, it records one review dispute per recheck command. Only an
accepted approve on that dispute authorizes one remediation continuation. The
rechecked task and evidence remain immutable. The continuation receives fresh
verification and independent review above the recheck's findings round, within
the existing run-wide bound, and updates the same owned PR through the exact
expected-old-head lease.

A blocked cycle may have stopped before publication. Its continuation retains
that cycle in the chain, while the last actually published ancestor supplies
the PR and expected old head. It never invents a ready binding for an
unpublished candidate. If no PR has ever been published, approve records a
durable acknowledgment-only refusal and starts no producer. A completed work
unit refuses approval at acceptance; completion after acceptance records the
same kind of durable refusal before remediation starts. Neither rechecking
trust nor replaying a command grants new producer authority.

### 5.16 The Durable Scheduler

One scheduler owns every durable deferred check: PR watches, deadlines, and
subject-bound polls. It represents them as a closed union of schedule kinds with
fixed Go types and trusted event constructors. 1B implements only the kinds that
have 1B consumers: the PR-checks deadline, the review-wait threshold, and the
installation poll, plus the permanent trusted-config jobs (doctor, janitor,
image upkeep; not proposable, no expiry requirement).
No kind watches the target branch. A `ready_for_final_review` item shows the
target tip its handoff checked, and a later advance of that branch never marks
it stale (Section [7](#7-review-policy), revision 110). Merge or close is still
observed by the reconciler below.

The doctor, the janitor, and the onboarding pending-install-or-expansion poll
already run before 1B on plain tickers under their Section [10](#10-operations-and-onboarding) obligations. The
scheduler adopting them is a 1B migration that preserves those obligations,
never a precondition for them.

The proposed-watch, scan-sweep, and grant-expiry kinds are planned extensions
that arrive with their consumers. Proposed watches wait past the three 1B timer
kinds, and an approved watch proposal is representable only once its kind and
consumer land. Scan activation stays Phase 2.
Landing is neither a schedule kind nor a scan, and Freeside doesn't land
(Section [5.19](#519-deferred-subsystems-provisional-contracts),
[Landing Queue](#landing-queue-withdrawn)).

Stateless process heartbeats stay plain tickers. Active-resource reconciliation
(Section [5.11](#511-github-integration-reconciliation-plus-intake)) also stays outside the kind union. Per-resource
conditional-request polling observes PR state, checks, merge and close, and
native review activity. That polling is a continuous process cadence on a plain
ticker, and `ready_for_final_review` items observe merge or close through it.
Schedule kinds carry durable, subject-bound deadlines and watches, never the
reconciler's cadence.

Proposed watches (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)'s effect registry) require an expiry and are
bounded by a minimum cadence; per-subject, per-project, and global active-watch
caps; maximum occurrences or explicit renewal; and coalescing of proposals,
cards, and notifications.

Occurrence identity is (`schedule_id`, `generation`, `nominal_fire_at`). Missed
fires coalesce to the latest nominal occurrence with a recorded gap. Fire-time
validation runs before event construction. It covers project binding, resolved
policy, expiry, activation state (Section [5.9](#59-durability-effectively-once)), operating-mode eligibility
(Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)), and subject existence. Operating-mode eligibility is
kind-specific. Permanent trusted-config jobs run in every operating mode, so the
doctor and janitor keep their Section [10](#10-operations-and-onboarding) obligations in `attended_dev`, and image
upkeep keeps each project's image in service there too (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)). Workload
kinds require the operating mode their consumer demands.

The event carries the expected schedule generation and subject version, and the
consuming handler rechecks both. A stale event is never silently discarded: the
handler recomputes and either re-arms (new generation, corrected binding) or
records proof that the condition no longer applies. Consumption and its outcome
commit in one transaction; otherwise the occurrence stays durably pending and is
redelivered. A one-shot deadline always ends fired-and-handled or explicitly
resolved. Firing never extends or preserves authority. Schedule state is
durable, queryable, and synced.

### 5.17 Follow-Up Issue Filing

Filing a GitHub issue is a fan-out effect. It can start workflows, notify
people, and wake integrations, and an issue those systems create in response
could re-enter intake as new work. Filing has two paths (Section
[3.2](#32-the-interruption-budget)). On the autonomous path, the default, a
filing dispatches without a card when `gates.follow_up_filing` resolves off
and the project's trust profile has accepted the `issues` set of the
issue-automation audit (Section [5.5](#55-the-ci-trust-boundary)). With the
gate on, every filing takes the `effect_proposal` card's per-proposal
approval (Section [4](#4-the-attention-model)), as it has since 1B.1. With
the gate off and that acceptance missing or refused for drift, the filing
takes the card with a notice naming the missing acceptance. On either path,
ledger lineage at intake, the per-field screen, the policy-derived target,
and the caps below hold the fan-out, not a person reading each proposal.

A comment on an issue the task is already bound to is not a filing and takes
no filing gate. The specification comment (Section [5.11](#511-github-integration-reconciliation-plus-intake)) carries its
own, smaller fan-out rules. A comment on any other issue is the
`issue_comment` effect kind (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)),
gated by `gates.issue_comment` and dispatched on this section's intent
ledger.

The issue-event authority profile is not a filing precondition (revision
121); it serves intake only (below). It is digest-bound and
freshness-limited, and it covers a complete enumerated authority surface. An
unknown or uninspectable surface makes the repository ineligible. The profile
is revalidated whenever intake relies on it, and it fails closed on drift.
The eligibility predicate: every known transitive issue-creation or labeling
path must be (a) ledgered before intake, (b) proven unable to become
intake-eligible, or (c) structurally forced to propose. That requirement
covers every path in the complete enumerated authority surface, not merely
the known paths. Without a current valid profile, label intake in a
repository where Freeside has filed stays demoted to propose.

Intake eligibility requires event-level authority proof, checked at the final
intake transition. The proof is either ledgered proposal-instance lineage or
explicit human admission. That lineage is a daemon-authored ledger that maps to
the canonical numeric issue ID under the canonical repository ID; markers in
issue content carry zero authority. An event without proof is forced to propose
even when current configuration validates, because current-state revalidation
cannot authenticate a historical event (drift-create-revert is assumed
reachable).

Repository, filing identity, labels, and milestone derive from trusted policy
and task lineage, never from proposal text. The one exception is a single
`kind:*` label: the authoring site may name a work kind from a fixed enum
(feature, fix, or chore), a fixed table in code maps it to its label, a value
outside the enum is refused, and a filing with no authored kind carries no
kind label. Every agent-controlled textual field
is screened under a versioned ruleset on the Section [5.5](#55-the-ci-trust-boundary)
commit-message-screening pattern. The effect identity is the proposal-instance
ID (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)). Idempotent check-before-create and crash-after-create
reconciliation key off it. Origin and canonical issue ID live in the immutable
daemon ledger. Discovered candidates are validated (repository, App authorship,
expected ledger bindings; markers in issue text are rendering hints, never
matching keys) before adoption.

A durable creation intent fences recovery and precedes the API call. Each
attempt durably records a dispatch-started marker before it sends the create
request. Unledgered creations serialize per repository, because a repository
is the candidate collision domain: filing identities in one repository share
App authorship and candidate-visible fields. So recovery has at most one outstanding intent per
repository to bind. Only an intent with a dispatched attempt may adopt a
candidate: before its first dispatch it has created nothing, so any candidate
is foreign. The intent durably records the IDs of the validating App-authored
candidates it sees before its first dispatch, its pre-dispatch ID set (as in
Section [5.11](#511-github-integration-reconciliation-plus-intake)). A
candidate is a validating App-authored issue created in the intent window and
outside that set. A dispatched intent adopts a single candidate. With no
candidate, it follows the specification comment's create rule (Section
[5.11](#511-github-integration-reconciliation-plus-intake), Idempotency and
crash recovery), because GitHub offers no idempotency key for issue creation
either, so an empty listing cannot show that a create failed. A create needs
evidence that no earlier create for this proposal instance committed. Two
things are such evidence. No attempt has a dispatch-started marker. Or the last
attempt ended in a recorded response in which GitHub definitively rejected the
request before creating anything. As in Section
[5.11](#511-github-integration-reconciliation-plus-intake), the status class
alone is not the test: the implementing unit lists the responses that show
rejection before creation, and a response outside that list is unproven. A
rejection before creation is transient or definite. A transient one, such as a
rate limit, retries within the Section [5.9](#59-durability-effectively-once)
bounds and the caps below, and so does an attempt that never dispatched. A
definite one, or a transient one whose retry bound is spent, records a
terminal `refused` outcome with its reason class. Every other dispatched
attempt is unproven: a 5xx response, an unclassifiable or truncated response,
a timeout, or a lost response. Recovery waits a policy-set settle interval,
lists again, and adopts a single validating candidate that appears. Residual
ambiguity is any of three cases: two or more validating candidates, a listing
that cannot complete, or an unproven attempt with no candidate after the
settle interval. It is never a retry. Recording it records a terminal
`ambiguous` outcome for the creation intent in the same step and raises a
`system_health` item that names the repository and the proposal instance.
Acknowledge keeps its Section [4](#4-the-attention-model) meaning, seen and
never resolved.

A terminal outcome (ledgered, `refused`, or `ambiguous`) ends the repository's
outstanding intent, so later filings there go ahead. An ambiguous create may
still commit afterwards, and its issue would pass a later intent's candidate
validation, since both share App authorship and candidate-visible fields. So
once a repository holds an `ambiguous` filing outcome, no later intent there
adopts a candidate at any step: an unproven attempt is residual ambiguity at
once, and only a recorded success response ledgers an issue. The outcome is
permanent. A stray issue from a late commit carries no ledgered lineage, so
intake forces it to propose like any event without proof. Rate, depth, and
cost caps come from resolved policy and bind both paths; each is a default
the project inherits (Section [3.2](#32-the-interruption-budget)).

Freeside-origin issues enter intake as propose, never `auto_start`, and this is
enforced at every intake observation, including after relabeling. All label
intake demotes to propose in any repository where Freeside has ever filed and
no current valid issue-event authority profile exists. Automation-created
descendants cannot be attributed there. So no unattributed labeled issue in a
Freeside-seeded repository is trusted for `auto_start`. A current valid profile
restores `auto_start` eligibility only for the non-Freeside-origin issues it
admits that pass the intake proof check. Freeside-origin issues stay
propose-only whatever the profile state.

### 5.18 The World Model: Post-Merge Recompute and Frontier Projection

After a merge, the daemon recomputes its map of the project: what completed,
what is now unblocked, and what could run in parallel. Capture hooks record
work-unit bindings, completion criteria, dependencies, and scope from 1B.0.
Projection computation and its UI land in 1B.2 (Section [11](#11-roadmap-build-order-and-coordination)).

A merge marks a task done only through its current, non-superseded
daemon-recorded work-unit binding and completion criterion (for example, the
bound issue closed by the merged PR). Revising or replanning that binding
supersedes the previous completion binding. A late merge against a superseded
binding remains history; it cannot complete the current task, release its WIP
slot, or unblock dependents through task completion.
The per-run work-unit declaration carries the task's recorded scope,
dependencies, and completion criterion. Partial, stacked, or related merges
do not complete tasks. The frontier projection uses only explicit declarations:
dependency edges, declared
path scopes, and merge state. It binds to a
per-resource freshness vector (reconciliation is per-resource; there is no
global cursor to wait on). It renders per-resource staleness and incomplete
coverage explicitly. "No declared mechanical conflict detected" is the
strongest daemon fact; inferred parallelism is a labeled planner claim; unknown
scope serializes. The planner judgment call waits past 1B.

### 5.19 Deferred Subsystems: Provisional Contracts

The contracts below are design constraints for deferred subsystems, recorded
now and re-reviewed at implementation. None is scheduled inside 1B.

#### Scoped Consent Grants (Deferred past 1B)

A standing permission binds:

- The canonical repository ID.
- The effect kind.
- An effect-specific authority identity union (GitHub App identity, provider
  auth identity, or none).
- The trust, policy, and profile digests.
- The operating mode.
- Cost, use, and concurrency limits.
- A validity interval.
- The effect constructor/schema version.

A constructor change invalidates the match. The daemon selects matching grants;
agents and runs never nominate one. Issuing, renewing, widening, or extending a
grant requires version-bound human approval or a trusted-configuration change;
inference and runs may only propose. Grants are immutable: a renewal or a
changed binding creates a new grant. The operator can always revoke a grant
directly.

Before the first irreversible request, the executor does three things
atomically:

- It matches every binding against current state.
- It reserves use, cost, and concurrency capacity.
- It marks the attempt started under the exact grant and constructor version.

The durable EffectAuthorized intent is the linearization point: it binds the
grant ID, constructor version, payload digest, active epoch, and fencing token.
A revocation committed before the intent prevents it. A revocation after the
intent does not prevent reconciliation or adoption of an effect that may already
have occurred. Reconciliation and adoption run under least authority, and
anything wider raises attention. But if reconciliation proves the irreversible
request was never sent, or that the effect is absent, no new request may be made
under the revoked grant. A new request requires a current grant, lease, epoch,
and a new intent. Reservations confer no authority, and revocation invalidates
them. Use and cost reservations (accounting) are distinct from fenced
concurrency leases (correctness).

In portable mode, grant changes and authorized intents acknowledge only after
they reach the remote frontier. After takeover, a stale fencing token permits
reconciliation only; creating an absent effect requires a new current grant,
lease, epoch, and intent. The daemon-owned effect executor enforces fencing.

Grants pre-answer a risk acknowledgement only; digest- and head-bound approvals
and non-waivable gates are untouched. Until this is built, per-run authorization
continues (an accepted cost; revisit at the 1B exit).

#### External Findings Ingestion (Deferred)

Externally produced reviews are
quarantined at entry. They enter as quota-bound advisory proposals (a future
effect kind added to the Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) registry with this subsystem) with
`external_untrusted` provenance, a raw-source digest, and a reconstructed
project and head binding, never an asserted one. The authenticated ingestion
actor is recorded separately from the claimed producer. The operator-selected
ingestion target is recorded separately from the artifact's own source binding
(exact / claimed / unknown; promotion to any blocking role requires exact).

Quarantined findings cannot block readiness, enter Section [7](#7-review-policy) adjudication,
trigger remediation, or consume remediation budgets. Automatic blocking or
remediation requires source-specific admission or explicit human promotion,
deduplication, and a declared authority-site contract (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)). External
findings never satisfy ReviewSource freshness, independence, or
review-completeness. For review activity on a published PR, source-specific
admission is the trust profile's `external_reviewers` allowlist (Section
[5.5](#55-the-ci-trust-boundary)), re-checked against the active profile whenever an external
finding is read for authority and never stored with the finding.

#### Pre-Publication Adversarial Pass (Deferred)

An optional adversarial
self-review before a PR opens, so the external reviewer starts from a higher
floor. It reviews the daemon-constructed publication candidate after hostile
import, never the raw workspace. Each pass binds the exact candidate head and
invocation inputs; resolved policy bounds when it stops; the pass holds no
direct remediation or publication authority. Each remediation repeats the
gauntlet, verification, and the adversarial pass itself. This is distinct from
the Section [7](#7-review-policy) review requirement, which itself anchors pre-publication
(revision 28): the Section [7](#7-review-policy) pass is required; this pass is optional and
deferred.

#### Landing Queue (Withdrawn)

Freeside builds no lander (revision 153). Merging stays on GitHub, outside
Freeside. How a project merges is its own process, whether by hand or with a
lander it runs, such as the `land-approved-prs` skill under this
repository's Landing Record in `AGENTS.md`, and nothing here changes Goal 7
or the merge Section [5.5](#55-the-ci-trust-boundary) relies on. Freeside's part ends at the ready card, and
resumes when a PR is handed back: Section [7](#7-review-policy)'s hand-back cycle reworks it
on the current tip.

A lander serves a whole repository and holds authority over every PR in it,
whoever opened it, while Freeside acts for one operator (Section [1](#1-what-freeside-is)). A lander
inside the daemon would either run beside another lander, with no single
approval order, or need authority across operators that this plan doesn't
grant: whose approvals count, whose hand-backs another operator's daemon
trusts, and whose App merges everyone's work. The
[decision note](../devlog/2026-12-10-1030-withdraw-landing-queue.md) records
the options rejected, the findings a later design starts from, and when to
revisit.

#### Managed Reachability Relay (Deferred, Unscheduled)

A future managed relay
may provide authenticated bidirectional byte transport between an enrolled host
and its paired clients. `freesided` stays loopback-bound and holds an outbound
connector authenticated by the Section [5.9](#59-durability-effectively-once) host identity; clients use ordinary
HTTPS/WSS; the transported protocol is Signet, unchanged (Section [5.2](#52-the-daemon-and-its-supervisor)).

The Signet channel is end-to-end protected and daemon-anchored. A relay that
terminates edge transport TLS carries only an opaque inner channel. The client
authenticates that channel against a Freeside-owned control-plane identity. That
identity is independent of relay-controlled hostnames or PKI, and it stays
stable across enrolled-host takeover (Sections [5.9](#59-durability-effectively-once) and [5.10](#510-coherent-backup-encrypted-checkpoints)). So a paired client
survives a graceful or crash takeover without re-pairing. The per-host Section
[5.9](#59-durability-effectively-once) key authenticates the host to the relay, never the daemon to clients.

Anchor succession is a control-plane ceremony: only the control plane's own
existing anchor authority may admit a successor, never the relay or any hosted
service. Stability across legitimate takeover never licenses one copied,
unrevocable private key; the Section [5.9](#59-durability-effectively-once) no-omnipotent-key rule applies.
Compromise recovery may rotate the anchor and force re-pairing rather than leave
a compromised anchor trusted.

Connector admission and continued routing bind to the current Section [5.9](#59-durability-effectively-once) active
host and epoch. An enrolled standby or a returning stale host holds a valid host
identity but never presents as the serving daemon, and a host that is not active
refuses authoritative Signet service regardless of routing (the Sections [5.9](#59-durability-effectively-once) and
[5.10](#510-coherent-backup-encrypted-checkpoints) fencing stays the authority backstop). So relay misrouting degrades to
reachability loss, never to stale state or premature command acceptance.

Pairing bootstraps from the pairing secret itself, not from any certificate the
relay could present. It must resist a relay-positioned attacker who guesses or
multiplies attempts against a short code. So Signet authentication material
(device credentials, pairing codes and grants) is never readable or replayable
by the relay, and a relay presenting a valid edge certificate cannot impersonate
the daemon to collect it.

The concrete mechanism (key-succession chains, device-pinned bindings,
secret-authenticated bootstrap) is implementation-time design under this
contract's re-review. Before any relay is accepted, that re-review must refute
these paths: credential-replay, pairing-race, pairing-secret-guessing,
daemon-impersonation (including unauthorized anchor succession), stale- or
passive-host routing, takeover-stranding, and compromised-anchor-revocation.

The relay must not:

- Become workflow authority.
- Interpret or independently execute AttentionItem or ClientCommand semantics.
- Read, retain, or replay Signet authentication material.
- Possess provider or GitHub credentials.
- Persist authoritative workflow state.
- Grant any action unavailable through Signet.
- Make Freeside-operated infrastructure necessary for standalone operation.

Relay loss is reachability loss, never control-plane state loss. A hibernating
per-host rendezvous (for example a Cloudflare Worker with a per-host Durable
Object) is a plausible first implementation. Neither Durable Objects nor any
provider enters the application architecture or protocol contract, and the relay
protocol must stay implementable by a self-hosted or third-party service.

Artifact bytes stay daemon-served over the relay by default. A delivery cache
for large artifacts is a separate deferred concern, taken up only if measured
payloads demand it, and artifact authority stays local and digest-addressed
regardless.

#### Readiness Registry (Deferred)

When built, it is a projection over current
typed proofs, recomputed on read, never a stored ready bit. The Section [10](#10-operations-and-onboarding)
doctor consumes it.

## 6. Verification

Verification defines “done.” It is deterministic, engine-run, and controlled
by a trusted recipe. It includes evidence capture. In ward mode, a ward's room
and the slot executor's are clean rooms. In cordoned mode, no clean room runs
for any candidate: every candidate's verification runs as cordoned checks on a
host, under the cordon as the run account, proving that the recipe's commands
passed there for that commit, with the weaker promises Section [14](#14-risks)
lists, and the project's CI and the owner's review are the independent check. A
verdict records the class and host that ran each of its commands (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
Verification; revisions 137 and 150). Its outputs are
run-bound artifacts cited by AttentionItems. False-ready tracking under Section
[12](#12-exit-criteria-definitions) starts on day one.

### Trusted Build Caches

A ward room may start from a warm Go build and lint cache that the daemon
built, so a verification, a handoff check, or a warded writer doesn't compile
the project from scratch (revision 138). The cache is trusted control-plane
input, like the project image, so a seeded room is still a clean room. Its
rules:

- **Built only from merged code.** The daemon builds a cache only from a
  commit on the project's default branch, in a clean ward room that starts
  cold, by running the ward-mode approved recipe. No writer, candidate, or
  unmerged commit builds one, and no cache is built from another.
- **Bound to what built it.** A cache is content-addressed and bound to the
  builder's toolchain digest and the project image digest. A room uses a
  cache only when its content matches its digest and both bindings match
  the room's own.
- **Read-only at its source.** A room receives the cache read-only and copies
  it into its own writable cache. Nothing a writer, candidate, or verifier
  writes ever reaches a stored cache.
- **No test result is reused.** A seeded run executes every test it selects;
  a cached pass is not a run. Compile, vet, and lint output keyed by its
  inputs may come from the cache, as it does within one run.
- **An unusable cache decides no verdict.** A cache that is missing,
  mismatched, or refused means a cold run, never a failed, skipped, or
  passed check.
- **Named in the proof.** A pass names the cache its room was seeded from,
  or that the run was cold (The Verification State Algebra, below).

The cache covers ward rooms in ward mode: a project image's verification and
handoff-check rooms and warded writers. It is not agent continuity, since no
invocation writes it (Section [5.8](#58-control-plane-trust)). In cordoned mode
no ward room runs, and cordoned checks keep the host caches shared with every
run; in ward mode the slot executor keeps its offline dependency cache (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
Verification and macOS Execution; revision 150).

### The Verification State Algebra

Every check's result is recorded honestly. A check either passed, with proof
that it ran against exactly this code and policy, or it failed, or it did not
run. Nothing passes by omission, and one check's proof cannot stand in for
another's.

Every requirement resolution binds the requirement identity, the
requirement-set digest, the daemon-floor/registry generation, the resolved
policy, and any durable sampling decision. Both branches share that binding, so
a proof cannot structurally occupy another requirement's state. A pass carries
proof: the candidate head; the base or prospective-merge identity for any
requirement whose evidence depends on one (integration checks, Section [7](#7-review-policy) review
passes); the recipe digest, which for cordoned verification is the digest of
the recipe read from the cycle's default-branch commit (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
Verification; revision 160) and for ward mode is the project image's explicitly
approved recipe; the trusted build cache's digest, or that the run was
cold (Trusted Build Caches, above); and the resolution digest. The re-gate
binds the candidate head and the requirement-set digest, never the current
target tip. The base a proof names is evidence of what ran, so a later
advance of the target branch leaves the proof valid (revision 110). The
cache a proof names is evidence of what ran in the same way: a seeded and a
cold run prove the same thing, so a later cache build leaves the proof valid
(revision 138). The handoff check's own
proof names the tip and the prospective merge it verified (Section
[7](#7-review-policy)); the daemon builds that merge locally and never pushes
it, so the head the forge shows stays the candidate head. A handoff proof
satisfies only a handoff at the same tip and merge, and when the tip differs
from the evidence base, a proof that names no merge never satisfies the handoff
check.

Waivers exist only inside Failed and NotRun. They apply only to required checks
in registered waiver-eligible classes. Each one names the waived dimension and
the granting authority. The closed set of granting authorities contains
explicit human approval and daemon-owned trusted configuration. Resolved policy
alone can't mint a waiver, and inference may only propose one. Policy may
tighten daemon-owned applicability and requiredness floors but never weaken
them. Non-waivable classes have no waiver representation.

Readiness evaluation starts from the complete current requirement set. An
absent record evaluates as required plus NotRun, which blocks. The aggregate
verdict distinguishes Blocked; ReadyClean, where every applicable check passed;
and ReadyDegraded, any non-clean outcome that still permits progress: waived
required checks and/or optional Failed/NotRun as advisory outcomes, with at
least one of those nonempty. Rendering exposes both classes; no downstream
consumer receives a flattened boolean. The re-gate runs at the
publication/admission effect boundary. It binds the exact current
requirement-set digest, floor/registry generation, policy, sampling decisions,
and waiver lifecycle state. A historical proof matches only when its binding
matches exactly. Historical applicability keeps its run-time digests.

Illustrative annex (non-binding):

    CheckState {
      resolution: RequirementResolution {
        requirement_key, requirement_set_digest,
        floor_registry_generation, resolved_policy_digest,
        sampling_decision? },
      state:
          NotApplicable { resolution_proof }
        | Applicable {
            requirement: required | optional,
            outcome:
                Passed  { proof: CheckProof }
              | Failed  { waiver?: ValidatedDegradedWaiver }
              | NotRun  { waiver?: ValidatedDegradedWaiver } } }

    ReadinessVerdict =
        Blocked       { reasons }
      | ReadyClean    { evaluation_set_digest }
      | ReadyDegraded { evaluation_set_digest, waiver_ids,
                        advisory_outcomes: [{ requirement_resolution_digest,
                                              outcome: Failed | NotRun }] }

    evaluation_set_digest commits to the complete canonical current
    CheckState set: resolutions, outcomes, proofs, waivers, advisories.
    CheckProof carries the base or prospective-merge identity wherever the
    requirement's evidence depends on one, and the trusted cache digest or
    a cold marker, as evidence of what ran; the digest does not shift when
    the target branch advances or a new cache is built after the proof.
    waiver? is representable only when requirement = required and the check
    class is registered waiver-eligible; the real types enforce this
    structurally (the annex elides it for brevity).

## 7. Review Policy

Independent error detection is the goal. Provider diversity is one way to
achieve it.

**Review is a durable stage that Freeside invokes and orchestrates in the run
workflow** (decider: user; revision 25). The stage requests and acknowledges
review, ingests normalized findings, adjudicates them (Finding Adjudication,
below), drives remediation, reverifies, re-reviews the new head, and escalates
a stalled or exhausted loop to durable attention. The first production
ReviewSource is a local Codex invocation that Freeside invokes. When
GitHub-native Codex review is observed, it is recorded as best-effort extra
evidence; it never satisfies the review requirement. The trigger falsification
behind this is recorded in Sections [5.3](#53-execution-stagedriver-and-reviewsource) and [13](#13-decisions-log) and on #427.

**A review with no structured answer is a failed review** (revision 146),
never "no findings", whatever the harness reports. Antigravity's headless
route reported a review whose commands were denied as a success, once with a
null answer and once with an empty finding set. So its adapter fails a null
answer, and its launch allows the repository reads a review needs, so that a
deny doesn't leave the reviewer blind; an empty finding set from a blinded
review is a residual (Section [14](#14-risks))
(Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
Sign-In the CLI Holds).

**Review covers the head; handoff checks it against the current tip**
(decider: user, 2026-11-04; revision 110; #2629). Each review pass binds the
exact candidate head it reviewed and records the base it ran against as
evidence. A new candidate head invalidates the pass and requires re-review. A
later advance of the target branch never invalidates a pass, a verification
proof, or a ready state (Section [6](#6-verification)).

Handoff is publication of the candidate head to the pull request: the first
publication and every successor publication, such as a feedback return or a
remediation continuation. At handoff, the publication-time workflow audit
resolves the target tip, and nothing weakens it. The evidence base is the base
every base-dependent proof of the head names; proofs that name different bases
count as a moved tip. When the tip is the evidence base, the head's own proofs
satisfy the handoff check and the daemon publishes. When it differs, the daemon
builds the prospective merge of the unchanged head into that tip in its own
checkout and never pushes it. It verifies the merge in a clean room under the
admitted recipe in ward mode, or on an eligible host under the audited tip's
default-branch recipe in cordoned mode (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
Verification; revision 160), and records the tip and merge it checked. When the
recipe matches the run's verification recipe, or on a re-entry cycle's in-place
handoff in cordoned mode when the tip changed the recipe, the daemon publishes
the unchanged head; on a first publication in cordoned mode where the tip
changed the recipe, the publication gate refuses the merge proof whose recipe
differs from the run's and ends in a rerunnable base-advanced block without
publishing. Review
is not rerun, because it covers the head and the merge adds nothing Freeside
wrote. The tip stays the one the audit resolved: an advance while the merge is
verified, or before the publication lands, starts nothing. Every publication
binding that names a base SHA, such as the source-issue closure approval, names
that tip, so an approval bound to an earlier base no longer matches and fails
closed.

A conflict found at handoff is resolved before handoff. A conflict is a
textual conflict or a verification failure on the merge. A remediation at the
current tip produces a new head, which is verified and reviewed again like any
head Freeside changed, and then meets the handoff check again. It runs as any
remediation does: its rounds count toward `hard_round_limit`, Finding
Adjudication governs its findings and their dispositions, its repository
instructions and, in cordoned mode, its handoff verification recipe come from
the trusted base at that tip (revision 160), and an exhausted bound ends
it as any exhausted loop ends. Until that remediation exists, a conflict ends
the run with the existing `publish_blocked` item, its reason naming the
conflict.

After handoff, a changed head is verified and reviewed again and handed off
under the same check. That covers a feedback return, a remediation
continuation, and a head someone else pushed. A target-branch advance alone
starts nothing: no check or review reruns, and the run does not re-enter.

A pull request the lander hands back is reworked on the current target tip.
Freeside adopts its current head, even one it did not push, only while the
pull request carries the configured hand-back label and an admitted account
has commented on that head, and only to verify and review that head in full
before any remediation or publication. The adopted head is then handed off on
the current tip as any head is. Freeside removes the label when the pull
request is ready again and leaves it when the cycle ends on a person; the
owner's earlier approval does not carry over to the reworked head.

**While the ready card is open, Freeside reads the required check on the head
it handed off** (revision 136). The required check is every check the target
branch requires, by branch protection or a ruleset, read from the GitHub
Actions jobs on that exact head, and only while the pull request is open,
unmerged, and on the bound head and base. The card shows whether the check is
pending, passed, or failed, and names the failed jobs. Freeside reacts to a
failure by what the jobs report:

- **A failed job that never got a runner is rerun,** at most twice per head,
  on a token that can do nothing but rerun. Rerunning needs the App's
  `actions: write`, which the owner accepts on GitHub; until then the card
  shows the failure and nothing reruns.
- **A job that failed at a step starts a check-failure cycle.** Freeside
  reworks the head it published as it reworks a handed-back one, with the
  failed jobs' names and log tails as untrusted input. The cycle ends ready
  on a new head or on a person, and its rounds count toward
  `hard_round_limit`.
- **Any other failure waits on a person.**

The check-failure cycle never adopts a head Freeside did not push, and no CI
text reaches GitHub. While the pull request carries the hand-back label, the
hand-back cycle owns the check. A required check that GitHub Actions doesn't
produce stays pending, because the App reads no other check or status.

**After the ready card closes, and against a target branch that advanced
after handoff, nothing in Freeside checks the PR.** Only the merge-time checks
the target repository enforces, such as required checks on an up-to-date
branch, cover that interval, and the lander's hand-back returns a failure
there. This is a named gap, not a commitment to close it: Freeside builds
no lander ([Landing Queue](#landing-queue-withdrawn)). A ready card
claims only the tip its handoff checked, so a later
advance makes none of its facts stale or false (Section
[12](#12-exit-criteria-definitions)).

The pass runs with fresh context independent of the implementing invocation, in
a read-only workspace, with no publication credentials, in both cordoned mode
and ward mode (revision 150). It receives repository instructions from the
trusted default-branch base that anchors the cycle (on a hand-back, the pull
request's merge base once the daemon's fetch proves it on the default branch;
revision 160), verification evidence, and the task's attachments, never the
implementer's reasoning history or saved session. In cordoned mode, the
reviewer may share a host with the writers it judges, the daemon's or an
extra one, and no placement rule separates them (revision 155). A rule
that kept each review off the hosts that wrote and checked its candidate
would block three things: a cache or tool that one host's runs share and a
writer poisoned; a compromised host returning both the passing checks and
the clean review of one candidate; and an uncordoned writer, whose device
processes and typed commands run outside the rule file, planting what its
own candidate's review later runs on that host, which takes an injected
writer and no compromised host. It would not block a candidate steering its
own reviewer through what it wrote, a compromised host forging the review
of any candidate it is sent, or an uncordoned run reaching another
candidate's review that runs beside it, and the credential that review
holds. The project's CI and the owner's review
are the independent checks. This is the accepted shared-host review
residual (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned Runs
and Execution Hosts, and Section [14](#14-risks)). Findings a host returns
are untrusted input, validated on the daemon's host as findings always are.
The review floor (a checkout the reviewer can't
write, and no read of its task's writer worktree or any writer run's saved
session) is a requirement not built yet; a cordoned review runs only once
the class's proof on its host and the adapter build's conformance record both
show it (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Admission). The
pass returns normalized findings with severity, location, and
explanation, and a stable cross-round identity is derived from them (#702). It
also records the provider, model configuration, invocation, cost owner, and
completion evidence.

Resolved policy bounds the loop: findings → adjudication → remediation →
reverify → re-review. Exhaustion or ambiguity produces a durable AttentionItem,
never a silent stall. Failure classification matches the publication boundary:
transient failures retry with backoff; configuration or quota failures create
attention; durable contradictions fail loudly.

### The Pre-Publication Review Anchor

**Resolved fork (decider: user, 2026-08-05; revision 28): the review anchor is
pre-publication.** Implement → verify → review → clean: publish. The PR opens
already reviewed, and forge checks still gate merge. The stage first landed
PR-anchored (#427, PR #490) under the then-open fork; #527 (PR #530)
re-anchored it pre-publication.

The internal loop is the agent's pre-push work; the PR is the collaboration
surface. The PR list stays a decision queue, not a work queue. Post-publication
state is the expensive place to be correct (the #496/#514 ready-identity class).
PR comments are mutable, so the authoritative ReviewRecord lives in the store
under either anchor, and PR-anchoring would mean building both surfaces. And the
owner's own drill-down uses (a progress pulse, forensic drill-down when agent
and forge disagree, and disposition reconstruction) are served by computed
readiness, the run timeline, and structured dispositions, not by comment
threads.

The owner's condition on this resolution pinned the EvidencePublisher's first
slice (Section [5.15](#515-evidence-and-images); #525, wave 5 per Section [11](#11-roadmap-build-order-and-coordination)): at publication, the PR
carried the disposition history, including review rounds, final dispositions
with reasons for declined and deferred findings, and the readiness derivation,
so the merged PR explained itself forensically on the forge. #525 persisted
per-finding dispositions with reasons and the readiness derivation, and
publication carried them to the forge.

The owner revised that condition on 2026-11-10 (revision 115). The PR body no
longer carries the disposition history: its digests and invocation ids served
Freeside, not the target repository's reviewer. The forensic record stays in
the store, the run timeline, and the clients' structured dispositions, and the
publication intent still binds the history's canonical rendering by digest.
The body keeps what a reviewer uses: the review's outcome, its rounds and
disposition counts, and each declined or deferred finding with its recorded
reason, labeled as claims in the Verification section.

The trigger falsification forced neither anchor; a Freeside-invoked reviewer can
review either surface. The PR-anchored shape stays the recorded,
considered-and-rejected alternative (revision 25's fork text,
docs/history/decisions.md). Revisit it when real usage shows the owner can't
trust review they didn't watch. That stays the fallback.

Review activity from outside the control plane includes human maintainers,
GitHub-native Codex when it fires, and other bots. On a published PR, that
activity is the external review response capability (Section [11](#11-roadmap-build-order-and-coordination), wave
8; #524). It never satisfies this section's requirement, which stays
Freeside-invoked and pre-publication. Which identities may start a round is
the trust profile's `external_reviewers` allowlist (Section [5.5](#55-the-ci-trust-boundary)); a
finding from anyone else is stored as history and drives nothing.

In an external cycle's first round at the admitted base, an unavailable
adjudication or a route requiring a second decision opens an executable
`review_dispute`. The cycle waits for a person to route every listed finding.
Fix starts remediation when the finding lies inside the declared paths;
decline and defer record an outcome and reply in that finding's thread. Defer
files no follow-up issue. Once every finding has an outcome, the cycle can
restore readiness. A card's finding set is fixed when it opens; later findings
start another cycle. Other external endings retain Discuss and Stop.

At intake, a review's body is a finding only when no usable inline comment
from that review produces a finding. With inline findings, the summary remains
on the pull request. This rule does not remove previously stored findings.

### Review Independence, Credibility, and Severity

The review stage was built in an order that preserved independence
(spine-confirmed on #427): first the #427 implementation unit, then production
runs with Claude implementing and Codex reviewing. The #397 Claude ReviewSource
promotion was next, gated on shadow-arm evidence; the owner authorized it
instead on 2026-10-21 (revision 92), so it starts by fiat and waits on no
evidence. #408 Codex execution routing moved to Phase 2 with the Codex driver
(revision 99) and still follows #397 when it returns, so a Claude reviewer
is selectable before Codex-implements plus Codex-reviews can be configured. The
first production Codex review pass is also gated on the applicable subset of
the Codex pre-adoption probes (#401: credential handling, vendor-instruction
binding, auth refresh, child-environment credential exposure), verified when
#427 is scheduled. A read-only workspace and withheld publication credentials
do not close those provider-credential and instruction surfaces on their own.

Routing comparisons use accumulated traces, including the 1B Claude shadow
arm. Shadow findings are recorded but never routed, and comparisons are
adjudicated blind where practical.

Codex execution, when Phase 2 schedules it (Section [11](#11-roadmap-build-order-and-coordination)), will make Codex-executes plus
Codex-reviews a same-vendor pairing. That weakens the independence this section
prefers, which is why the selectable Claude ReviewSource (#397) lands first.
With it, a Claude writer may be paired with a Claude reviewer on the same
lineage and the same usage pool; revision 65 below allows the pairing, and
every card and record shows the shared lineage group, never silently. In
cordoned mode, until a cordoned Codex review launch passes conformance, a
project needs a Claude reviewer (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency), Admission); when
Claude also writes, that same-lineage pairing is recorded and shown visibly as
above (revision 150). Shadow
findings stay recorded and never routed under the shadow routing policy; that
policy no longer gates #397.

Independence is a preference the operator expresses in the lineup or a task
line and a fact Freeside records. It is never a gate (owner decision, revision 65). Any
combination of providers may serve any combination of roles, and the
implementer and the reviewer may run the same selection, because Freeside has to
keep working when one provider is out of usage or down. Once selections are
admitted (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)), the record reads each admitted selection's lineage group, role by
role. The writing roles are the implementer and the remediator. The judging
roles are the reviewer, the finding adjudicator, and the drift auditor. For
each judging role, every card and record says whether it shared a lineage group
with a writing role, so a same-lineage review is always visible and never
silent. An Antigravity selection is of Google lineage, since it runs Google
models only (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
Sign-In the CLI Holds).

When providers allow a choice, the pairing that matters most is a judging role
against the writing roles. A judge that shares the writers' lineage errs toward
waving through its own family's work, which loses a defect. A judge that shares
another judge's lineage errs toward agreeing with it, which costs rounds that
the yield policy, the drift audit, and the ceilings below already bound.

Same-lineage pairing never loosens the ceilings below. No role supplies a
second adjudication "from a distinct agent" today, so that ceiling is met
deterministically or by an AttentionItem whatever the pairing. An agent second
adjudicator would be a new role, added by plan revision, with its own lineup
line.

Switching the review agent mid-run opens a new convergence segment. So the
yield policy never counts the new reviewer's first pass as the old reviewer's
next round.

The classifier is never the sole safety gate:

- A raw shadow finding that claims critical or high severity and receives a
  low-confidence classifier score cannot disappear silently.
- It receives a second adjudication, deterministic or from a distinct agent, or
  becomes an AttentionItem.
- A credible critical or high shadow finding blocks ready status.

Credibility is not a separate classifier output, and its guard is fail-safe.
Wherever this section says "credible", it names a deterministic guard anchored
on review-contract severity. Classification confidence can add protection to
that guard but never remove it. A critical or high severity finding stays
credible when classification is missing or low-confidence, because the landed
classifier annotates materiality, not finding validity. No model output can mint
or strip credibility.

The boolean is total across the normalized scale. Every finding, at every
severity, is credible until a distinct validity signal exists and marks it
otherwise at resolved-policy confidence. Today no landed signal can do that. So
credibility filters nothing, and the word's whole force is the critical/high
ceiling. A finding marked non-credible never fast-paths and never disappears. It
enters the model adjudication, and the critical/high second-adjudication ceiling
still applies there.

Severity resolves against a declared normalized scale: critical, high, medium,
and low. Each ReviewSource binding declares a deterministic mapping from its
native vocabulary to that scale. A missing or unmapped value fails protective
and is treated as high. The first instance is Freeside's normalization choice
for the production `codex_local` binding. It maps P1 → high, P2 → medium, and
P3 → low. This is Freeside's mapping decision, not a claim about the reviewer's
own semantics.

Some contamination is accepted. Freeside does not pass or fail based on routing
results.

### Finding Adjudication

**Every finding batch is adjudicated before remediation authority is exercised**
(decider: user; revision 31; #697). Routing findings straight to remediation
assigned nobody the judgment that decides what a finding means for the approved
task. A credible finding can be required by the accepted outcome yet
prohibited within its declared scope by the repository's own work-unit rules.
It can be a legitimate adjacent improvement. It can contradict the approved
specification. Or the
instructions that govern it can be ambiguous. Sending every finding to a
remediator risks silent scope expansion. Treating every non-local fix as
deferrable risks false-ready work, where the acceptance criteria depend on the
deferred fix.

Adjudication distinguishes whether a finding is credible, whether the approved
outcome requires it, whether the repository's own rules permit the proposed
remediation to land within this task's declared scope, and which safe route follows.

Each review round with findings produces one immutable, digest-addressed
FindingAdjudication artifact. The artifact binds the run, the exact finding
batch and round, the approved specification artifact digest, the trusted
repository-instruction snapshot digest, and the resolved policy digest. Its
inputs are the task's approved specification, the immutable raw findings with
their versioned classifications, the proposed remediation surface, the task's
declared path scope carried by the bound run's work-unit declaration,
repository instructions from the trusted base, prior
disposition history, and any available structured repository facts (Section [5.18](#518-the-world-model-post-merge-recompute-and-frontier-projection)
capture). The implementer's reasoning history is never an input.

The engine derives each finding's proposed remediation surface from that
finding's normalized locations. A model never supplies it. A batch never shares
one union surface. So an out-of-scope sibling cannot strip an unrelated in-scope
finding of its fast path. The surface is presumptive. Its enforcement backstops
are the import boundary's path-scope enforcement and the remediator's labeled
pushback. When a correct fix must exceed the surface, each backstop re-enters
adjudication as structured dissent.

Derivation fails closed: containment runs only over canonical
repository-relative paths, with their syntax validated against the trusted root
and their existence resolved against either side of the bound base and candidate
trees. So a finding on a file the candidate added or deleted keeps its
deterministic route. A finding whose location is missing, non-path, or
unresolvable in both trees yields no presumptive surface, and never a vacuously
contained `allowed`. When its goal relationship is `required`, it falls to
`unknown` or attention. A non-`required` finding routes by its own row, and that
row consumes no surface. One finding is the exception: the comment a hand-back
cycle answers names no path, because it asks for rework of the pull request as
a whole, so its surface is the task's declared paths. The engine grants it
`allowed`, and offers a person a fix for it, only while the task declares a
path; the import boundary still holds the fix to those paths.

For each finding, the artifact records two normalized axes, a recommended route,
rationale and evidence, cited repository rules, assumptions, viable
alternatives, and open questions. The route is the decision; the axes are its
evidence. A fast-path routing decision is an engine fact and carries no proposal
or confidence field.

An adjudicator proposal is a model-residue entry. It also records a
self-assessed proposal confidence on the declared ordinal scale. The engine
labels that proposal as model output and judges it against the same
bounded-below resolved-policy threshold. Each valid answer is accepted or
refused independently. A below-threshold answer waits for a person, without
discarding the other answers. Under `required`, it is stored as `unknown` with
the `park_unknown` route, retaining the model's confidence and rationale;
other goals retain their entry but cannot execute it without a human decision.
A failed call or invalid answer set (including missing, duplicate, foreign,
or malformed entries) still sends the whole batch to a person.

When any answer is below threshold, disputed, or held by the severity ceiling,
one routed `review_dispute` lists those findings and any accepted parking
routes in the round. Accepted declines and defers below the ceiling are
recorded before that item is raised, so their external thread replies can
proceed while the dispute is open. Recorded outcomes are final: the human
answer preserves their entries. Remediation waits until the person answers
every listed finding, then fixes the accepted and human-selected remediation
findings together in one dispatch. No unanswered finding is treated as fixed
or permits readiness.

A round needing no dispute retains its existing card and timing: accepted
parking routes raise `finding_adjudication`, and declines and defers wait for
the card's decision. Discuss revisions of that card retain whole-batch
acceptance. The card's alternative route choices remain available until it
is decided.

The vocabulary is repository-generic. Repository-specific language, such as a
lane, a serialized-contract rule, or an ownership file, appears only inside
cited instruction text and explanations, never in the normalized outcomes.

The goal-relationship axis states what the approved outcome makes of the
finding: `required`, `adjacent`, `contradictory`, or `unclear`. The
work-unit-compatibility axis states whether the repository's rules let the
proposed remediation land within the task's declared scope. Its values are `allowed`,
`work_unit_revision_required`, `separate_work_required`,
`human_decision_required`, or `unknown`. Validity constraints replace the raw
cross product. Compatibility is present exactly when the goal relationship is
`required`. That is the only case where remediating here is on the table. The
route is a function of the axes:

| Goal relationship | Compatibility | Route |
| --- | --- | --- |
| `required` | `allowed` | remediator → clean verification → re-review |
| `required` | `work_unit_revision_required` | park; recommend a specification revision through the `spec_approval` revision path where prose alone must change, or a replan (a new run under the task's revised declared scope) where that trusted scope itself must change (declared paths, dependencies, serialization), and a specification-only revision cannot alter that scope |
| `required` | `separate_work_required` | park; recommend prerequisite work (a Section [5.17](#517-follow-up-issue-filing) proposal where it is an issue), wait or stop; never defer-and-ready |
| `required` | `human_decision_required` | recommendation-led `finding_adjudication` attention |
| `required` | `unknown` | park plus recommendation-led attention; no scope widening |
| `adjacent` | absent | reasoned deferred disposition; its recorded reason and the adjudication artifact carry the follow-up recommendation, and the Section [5.17](#517-follow-up-issue-filing) filing path consumes that recommendation after the duplicate search below |
| `contradictory` | absent | reasoned declined disposition, or the `review_dispute` item, where the human adjudicates every listed finding through `adjudicate_findings` (Section [4](#4-the-attention-model)), when the finding's severity is critical or high (the ceilings' second-adjudication case) or the self-assessed proposal confidence is below the resolved-policy threshold |
| `unclear` | absent | recommendation-led attention with gating questions |

These eight rows are the complete valid vocabulary. Implementation fixtures
enumerate them, not a sample of the cross product. A necessary finding that is
incompatible with the task's current declared scope parks or replans the run. The
constraints make silent deferral structurally unrepresentable, because
`required` has no route to a deferred disposition.

**A duplicate search precedes every filing.** Before a deferred (`adjacent`)
or separate-work (`separate_work_required`) finding proposes a Section
[5.17](#517-follow-up-issue-filing) filing, the daemon lists the open issues
in the filing's policy-derived repository as candidates, each an opaque
handle, and a duplicate-search judgment site chooses "new" or one candidate
handle. It is its own site with its own authority contract (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)),
not the finding adjudicator, whose contract is ceiling-bounded annotation.
"New" proposes a filing. A chosen
candidate yields an `issue_comment` proposal on that issue (Section
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)),
not a filing. The site never names a target: an answer outside the listed
handles is invalid.

Permission has a presumptive baseline, not an affirmative-citation requirement.
Remediation is presumptively `allowed` when its proposed surface stays within
the task's declared paths carried by this run's work-unit declaration. And
`allowed` is representable only as an
engine-derived value. The deterministic declared-path containment check is its
producer, and the hand-back comment's whole-scope surface, also engine-derived,
is the only other. So model output cannot mint permission, and the adjudicator
structurally cannot infer permission to exit the declared surface.

Rule interpretation is required only where remediation would exit that surface
or a rule is affirmatively implicated. For that residue, an interpretation that
is missing, conflicting, stale, or low-confidence fails conservatively to
`unknown` or human attention. Without the presumption, every ordinary in-scope
fix would collapse to `unknown` and park the loop. On the deterministic path, a
rule that is affirmatively implicated reaches adjudication only through the
structured residue signals below or the captured repository facts. That residual
is accepted by decision: the downstream human merge gate backstops it, not
fast-path rule interpretation.

The stage is engine-run with a model residue (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry): deterministic policy
jobs stay engine-run; a model is invoked only where judgment is the work). The
engine derives compatibility deterministically wherever it is mechanically
decidable, starting with declared-path containment. It consumes the classifier's
materiality-with-confidence annotation as presumptive goal-relationship
evidence. Both fields use declared ordinal scales of `low`, `medium`, and
`high`. They match the landed classification vocabulary. So stored records need
no migration.

The fast-path predicate is exact. Materiality and confidence must each meet or
exceed their resolved-policy dispatch thresholds. The thresholds are bounded
below at `medium` or `high`, never `low`, and default to `high`. A `low` value
in either field is the low-confidence residue case by definition. A value in
either field that is missing, unrecognized, or below threshold never fast-paths.
It fails into the model residue.

Every term the dispatch predicate consumes (severity, credibility, materiality,
confidence, location, and surface) carries a declared scale, a named producer,
and a fail-closed fallback. A predicate input outside its scale is a malformed
annotation, never a routing choice.

The no-model fast path runs in one direction only, toward remediation. A
credible, confidently material, in-surface finding routes to the remediator with
no model adjudication call. The declared paths bound this preference for an
in-surface fix, which is the loop's normal work. Selecting the `adjacent`
deferral route always takes the model adjudication. Within this dispatch the
adjudicator is the only site that consumes the approved specification, and a
spec-blind materiality annotation cannot decide a spec-relative route. The
Review Drift audit below also consumes the specification, but it proposes
reversals and routes no finding.

The model residue is that deferral direction, boundary-exiting fixes,
contradicted specifications, ambiguous goals or rules, low-confidence
classification, and structured dissent. Structured dissent includes a
remediator's labeled pushback, a human challenge, or an attempted fix that the
import boundary's path-scope enforcement rejected. Each re-enters adjudication
instead of looping silently.

The adjudicator is a Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) ceiling-bounded annotation site on the
daemon-side inference contract. Its output is a labeled proposal and
explanation. It is never trust computation, transition legality, publication
eligibility, or proof that a finding is fixed. It cannot widen issue scope,
alter acceptance criteria, file an issue, or declare a finding fixed.

Ceilings: a critical or high severity finding, credible or not, never routes to
a declined or deferred disposition without either a second adjudication
(deterministic or from a distinct agent) or a durable AttentionItem. Malformed,
missing, or low-confidence output is never accepted. A failed or invalid
answer set sends the batch to a person; a valid below-threshold answer or a
ceiling-held decline or defer sends that finding to the routed dispute above.
Missing severity on an external finding counts as high. `unknown` remains the
compatibility representation of a below-threshold answer only under `required`.

Adjudication consumes the review loop's resolved-policy bounds. It also consumes
the cumulative Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) budgets attributed to root lineage. Every site ships
a deterministic fake. Routes terminate in the landed disposition vocabulary
unchanged (fixed / declined / deferred, reasons mandatory).

`fixed` still requires a later remediation review on the same base with a
different head, where the finding's stable identity no longer appears. A
re-emitted identity re-enters adjudication as a failed prior fix, never as a
fresh finding whose disposition can strand the original.

That absence proof keys on a finding identity that stays stable across the
remediation rounds of one work unit. That identity is the deterministic
`domain.Finding` fingerprint (#702) over the finding's review source, location
path, and whitespace-normalized explanation. The fingerprint excludes the
invocation, candidate head, severity, and line range, which can legitimately
change between rounds. A finding without such an identity fails closed, so a
finding whose fingerprint can't be computed is never declared fixed.

Adjudicated declines and deferrals cite the adjudication artifact digest in
their recorded reason. Parked runs never publish. So the publication-time
completeness rule (#525) is satisfied structurally, never by deferring a
required finding. That rule is exactly one final disposition per finding in the
current lineage.

Review completion is disposition-aware. A round satisfies the review requirement
when every finding in it carries a final disposition. `fixed` comes through
remediation re-review; declined and deferred come through their adjudicated
dispositions. A round fully dispositioned without remediation publishes without
a futile re-review of the unchanged head. Wave 6 replaced the earlier
clean-only publication check with this derivation, which the #525 readiness
derivation carries to the forge.

Human-facing adjudication always carries a recommended route and why, then
assumptions, repository-rule citations, viable alternatives with their
consequences, and a small set of gating questions. Section [9](#9-comprehension) sets where the
card shows each (revision 78). A bare "what should I do?"
interruption is defective. The recommendation is a labeled model proposal.
Bindings, containment verdicts, and cited instruction text are daemon facts in a
separate register (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)).

The human can accept the recommendation, choose an alternative, answer a
question, challenge an assumption, request further elaboration, discuss again,
or stop and leave the run parked. Each Discuss response re-invokes the stage
against the same version bindings. It produces a new immutable artifact that
records how the recommendation changed and which feedback changed it.
Conversational text alone grants no authority. Route execution binds to the
typed command, the artifact digest, and the item version (Section [5.14](#514-client-synchronization-and-conversations)). Policy
bounds the loop, and the loop stays parked while unresolved.

Repository rules may further restrict where work lands. They can never weaken
Freeside's non-waivable safety, trust, verification, or publication gates
(Section [3.1](#31-autonomy-inside-the-ward)). Admitted external review activity (#524) consumes this same
adjudication and routing, not a second path. Section [5.19](#519-deferred-subsystems-provisional-contracts) quarantine and
source-specific admission stay upstream, and a quarantined finding never enters
adjudication. Adjudication is not the deferred planner judgment call (Section
[5.18](#518-the-world-model-post-merge-recompute-and-frontier-projection)). It consumes captured work-unit facts as inputs and never computes
parallelism or frontier claims.

The classifier and the adjudicator are separate sites by decision. They differ
in inputs, in binding cadence, and in authority contract.

- Inputs: a finding with code context versus the specification, declared scope,
  instructions, and disposition history.
- Binding cadence: per-finding versioned annotation at ingestion versus
  per-batch digest-bound proposal.
- Authority contract: every site carries exactly one.

The 1B sampled classification accuracy measurement requires classifier output
measured independently of routing pressure.

The FindingAdjudication artifact, its persistence and sync exposure, the
`finding_adjudication` item type, the engine dispatch, and the adjudicator site
landed as wave 6 units (Section [11](#11-roadmap-build-order-and-coordination)). Any change to domain types,
migrations, StageDriver/ReviewSource surfaces, or API schemas splits into
`kind:contract` units with their generated consumers.

The normative-term discipline above requires a declared scale, a named producer,
and a fail-closed fallback for every predicate input and proposal output. It
also requires the valid and failure cells and their interactions to be
enumerated. This discipline was an acceptance requirement of that wave 6
`kind:contract` unit. Its typed schema and fixtures are the exhaustive
enumeration. This subsection states the design's constraints, not the field
catalogue.

### Review Drift

**The loop also judges the change as a whole against the approved
specification, not only the stream of findings** (decider: user, 2026-09-01;
revision 45; #1054). A drift audit asks whether the change has grown more
defensive than the specification needs. A deterministic floor, diff metrics
plus a growth stop rule, ships first; the model-backed audit follows once the
floor has measured how often it would fire.

As landed, the loop watches findings and nothing else.
`EvaluateReviewConvergence` stops a convergence segment on exactly three causes:

- `low_value_streak` (consecutive rounds with findings but no new material
  finding, counted since the last `continue_under_policy` decision, reach
  `low_value_streak_before_attention`).
- `fixed_recurrence` (a finding whose identity was dispositioned `fixed` earlier
  in the segment appears again).
- `final_review_findings` (the final review returns findings).

Yield history records per-round finding counts and the round outcome, nothing
about the diff. `hard_round_limit` is not a stop cause: reaching it narrows the
`review_diminishing_returns` card to `finish_now`, and the controller does not
evaluate rounds past it. The adjudicator (Finding Adjudication, above) sees the
specification, instructions, policy, declared paths, and the current batch with
its prior dispositions. No gate in the loop sees the diff's shape or how much it
has grown since round 1.

That misses one way of being stuck. Every gate judges one finding at a time,
and a reasonable finding can pass every gate while the change as a whole drifts
past the specification. A run can end over-built with a clean disposition
history, and the human finds out at `ready_for_final_review`. Today the owner
catches this by hand: after seven to ten rounds, a fresh-context agent is asked
whether the review has fallen into an over-hardening hole. Wave 8's charter is
that Freeside runs unattended and says when it is stuck, so the daemon must
detect this state itself.

**Diff metrics.** From round 1, the daemon computes each round's diff shape from
the ReviewRecord's bound base and candidate head: files touched, lines added,
and lines removed, for the round and cumulative. Both comparisons are named
pairs. The cumulative metrics compare the bound base with this round's candidate
head. The round metrics compare the previous round's candidate head with this
round's, and in round 1 the bound base with the round-1 candidate head, so the
two agree in round 1. The metrics are engine facts recorded in yield history,
never model output. They are also an allowlisted adjudication input from the
round they describe.

**Growth without blockers.** The floor's stop rule reads those metrics. When
`review.drift_growth_streak_before_attention` is set to N, and N consecutive
rounds with findings each grew the cumulative diff without ingesting a credible
critical or high finding, convergence evaluation stops with cause
`growth_without_blockers`.

Growth is one scalar: the cumulative diff's net size, cumulative lines added
minus cumulative lines removed against the bound base. A round grew the diff
when that net is strictly greater than the previous recorded round's; equal or
lower is not growth and resets the streak. Round 1 has no predecessor, so it
never counts as a growth round. Files touched and the raw added and removed
counts stay recorded facts and adjudication inputs, not part of this ordering.

The streak counts since the last `continue_under_policy` decision, exactly as
`low_value_streak` does, so continuing opens a fresh growth window instead of
parking on the next growing round. The card offers the landed actions. The rule
is off when the key is unset, so existing policies behave as they do today.

Convergence evaluation runs first each round, and every deterministic stop cause
wins: when `growth_without_blockers`, `low_value_streak`, `fixed_recurrence`, or
`final_review_findings` stops the loop, the audit below does not run that round.
A parked round needs no verdict, and no audit verdict can route past a stop that
policy already required.

**The audit.** When `review.drift_audit_after` is set to N, a review round with
findings from round N on runs a drift audit after the batch is adjudicated and
convergence is evaluated, and before remediation. A round that any deterministic
cause stopped runs no audit. The audit is a model call under the Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)
ceilings: it annotates and proposes, never decides; it ships with a
deterministic fake; and its pairing with the writing roles is recorded under
Review Independence, Credibility, and Severity, above, as the adjudicator's is.

Its allowlisted inputs are the approved specification, the round-1 diff, the
current diff, the dispositions and adjudication entries so far, the instruction
snapshot, and the round's diff metrics. Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) registers it beside the
adjudicator as the second site that may consume the approved specification; it
proposes reversals and routes no finding, so the adjudicator stays the only site
whose spec-relative judgment routes one. The implementer's reasoning history is
never an input.

Its output is one immutable, digest-addressed `DriftAudit` artifact bound to the
run, round, base, head, approved specification digest, and resolved policy
digest. The artifact carries a verdict, a self-assessed confidence on the
existing `low` / `medium` / `high` scale, a reversal list, and an explanation.
Each reversal names a finding identity, what to undo, and why the specification
does not need it. The audit is off when the key is unset.

**Fail-safe default.** The audit degrades; it never blocks the run or parks it
on its own failure. When the call times out, exhausts its Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) budget,
or returns no schema-valid artifact, the round records the failure as an engine
fact, produces no verdict, and the loop continues under the deterministic floor
and the landed stop causes, exactly as it does with the audit off. The site
does not retry beyond its budget. A failed audit never routes a simplification
round and never counts as the run's first `over_hardened` verdict.

**Verdicts.** `converged`: the change matches the specification and nothing
needs undoing. `over_hardened`: the change carries defensive work the
specification does not need, and the reversal list names it. `stuck`: rounds
keep producing findings and the change is converging neither way. The zero value
is invalid. The reversal list's cardinality is part of the verdict, and decoding
and reconstruction both enforce it: `over_hardened` requires a nonempty list of
distinct finding identities, and `converged` and `stuck` require an empty one.
An artifact that breaks this is not schema-valid, so it takes the fail-safe
default above and produces no verdict.

**Routing.** At most one automatic simplification round runs per run: only
the run's first `over_hardened` verdict can route to one. `converged` records
the artifact and the loop continues. `stuck` parks the run to
`review_diminishing_returns` with cause `drift_audit`. `over_hardened` routes
by `review.drift_audit_route`:

- `auto`, on the run's first `over_hardened` verdict and only when a review
  round remains: one simplification round. It is a remediation round whose
  instruction carries the reversal list beside the batch's routed fixes. Its
  re-review is an ordinary round in the same convergence segment and counts
  toward the hard limits, so the route requires that re-review to fit within
  the resolved `hard_round_limit`. At the limit the verdict parks instead,
  because the landed controller refuses a round past the limit and the card
  already narrows to `finish_now` there.
- Any later `over_hardened` verdict in the run, or `park`: the run parks to
  `review_diminishing_returns` with cause `drift_audit`, and the card leads
  with the verdict and the reversal list.

The Finding Adjudication ceilings apply unchanged. A reversal list is model
output, so the route gate validates it before it can do anything: every entry
must name a finding of this run whose effective latest disposition is `fixed`.
An entry naming an unknown identity, a finding from the round's own batch, or a
finding already declined or deferred fails the gate, and the verdict parks with
cause `drift_audit` rather than routing. Reconstruction re-proves the same
check, so a stored supersession always has the earlier `fixed` disposition it
replaces.

Reversing the fix of a critical or high severity finding needs a second
adjudication (deterministic or from a distinct agent) or a durable
AttentionItem; without one, the verdict parks with cause `drift_audit` rather
than routing.

A verdict whose confidence is missing, out of scale, or below the
resolved-policy threshold (the adjudication threshold, bounded below at
`medium`, so `low` always parks) never routes automatically and parks the same
way. A parked verdict still counts as the run's first, so no later verdict
routes automatically either. `drift_audit_route` is a policy flag so the default
can flip on evidence without a code change; `auto` is the recorded default
(Section [13](#13-decisions-log), revision 45), and the replay evidence unit (#1053)
recommends whether to flip it.

The card's actions are the landed ones (Section [4](#4-the-attention-model)). `continue_under_policy` runs
the simplification round the audit proposed only when the card carries a
validated reversal list. Otherwise it keeps its landed meaning exactly: the loop
resumes with an ordinary next review round and no simplification work. That
covers a `stuck` verdict, which carries no reversal list, and an `over_hardened`
verdict whose list failed the route gate, which the card says plainly so the
human is not offered work the daemon would refuse to run. `apply_then_finish`
and `finish_now` keep their landed meaning throughout. So the human can finish,
apply and finish, or simplify and continue, without a new item type or action.

**A reversed fix is a decline, not a recurrence.** A reversal must be
representable. Dispositions are immutable and keyed by finding and round, and
the store re-runs the binding that the round's review record lists that finding
(`daemon/internal/store/review.go`). So a reversal can neither overwrite the
earlier `fixed` row nor attach a decline to the remediation round that performs
it.

The contract unit therefore carries a supersession record. It is one immutable
row bound to the run, the reversing round, the superseded disposition, the
`DriftAudit` digest that proposed the reversal, and the authority that ordered
it, which is the re-derived auto-route gate record for an automatic
simplification round or the item, item version, and command identity for a human
`continue_under_policy`. Reconstruction re-proves that authority against current
state and fails closed, so the artifact alone never supersedes a disposition.

A finding's effective latest disposition resolves through that record, and the
reversal reads as `declined` from the reversing round on. A finding whose
effective latest disposition is already `declined` or `deferred` never appears
on a reversal list. The recurrence rule must read each finding's effective
latest disposition, so the finding's re-emission on the next review is a known
decline and never `fixed_recurrence`. Today the rule counts every `fixed`
disposition in the segment; the routing unit changes that.

The contract unit (#1048) carries the policy schema, the yield-history metric
fields (`ReviewYieldRound` is a synced type), the artifact, the verdict enum,
the disposition supersession record, and the new causes with their generated
consumers. The metrics computation and growth stop rule, the audit site, the
routing, the card rendering, and the replay evidence follow it in that order
(#1049 through #1053), floor before model site.

## 8. Observability and Optimization Telemetry

Telemetry uses typed relational rows with stable join keys. Transcripts are
drill-down pointers, not the primary data model.

Each run records:

- stage and all governing digests;
- per-key rein preset or override provenance;
- per role, the admitted selection, prompt, and launch digests, the treatment
  digest, and the requested, admitted, and observed selection facts (Section
  [5.4](#54-credential-modes-egress-profiles-and-concurrency));
- driver, credential mode, egress profile, and operating mode;
- the host the invocation ran on (Section
  [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution
  Hosts; revision 137);
- artifacts and their provenance;
- tokens and cost, as billable cost, reported usage, and quota consumed
  where the upstream exposes a unit, with the raw usage payload kept as a
  redacted, sourced derivative;
- the history from which the daemon computes its active and elapsed
  clocks and serves them with the intervals behind them, each hold with its
  reason (revision 126, tracker #3231);
- attempts, review rounds, and yield;
- classifier samples and shadow results; and
- outcome and human decisions.

Each judgment call records the Section [5.4](#54-credential-modes-egress-profiles-and-concurrency) call record. Role, site, treatment
digest, prompt digest, and site-contract digest are its comparison keys. Comparison by role is a query over these records; no experiment
service or stored projection is built.

Defect issues reference their producing runs and may carry suggested fault
classes. That closes the attribution loop.

Attention telemetry uses `AttentionDelivery` rows with honest status fields.
Open-to-decision time is the headline attention-latency metric. The Section [1](#1-what-freeside-is)
per-unit measure governs. Interruption-class rates are tracked. Card drill-down
opens are recorded per item and device, and sampled decision audits record
comprehension defects. Both feed the Section [9](#9-comprehension) measurements. Passive baseline
logging runs alongside Phase 1A. Usage is observed telemetry, never asserted
quota state.

**Work status view** (revision 126; not built yet, tracker #3231). The
clients show where work stands in one view: how many tasks sit at each
position now (a stage, a hold by its reason, or a wait on a decision), and
how the hours of a chosen period divide by class, such as agent work,
holds, and waits on a decision. The view reads stored records
only. It is observation, never authority: nothing it shows orders, admits,
or routes work.

Subscription allowance is a fourth quantity, distinct from the three a run
records (revision 77). Billable cost is what a run cost in money, reported
usage is what the provider's usage payload said that run consumed, and quota
consumed is that run's draw against a limit in the provider's unit. An
allowance observation is none of these: it is the provider's statement, per
usage pool and window, of how much of a subscription's allowance is used and
when the window resets, observed at a time Freeside records (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency),
usage observation). It includes usage consumed outside Freeside, which the run
records never see, and once its reset time passes it reads as stale, not
replenished, until a fresh observation lands (Section [10](#10-operations-and-onboarding)). Telemetry joins
the two by pool and time; it never derives one from the other.

Routing policy sits above the harness. Usage-limit-driven switching between
subscriptions is the first routing it absorbs (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), routing
policy; revisions 99, 103, and 107), for new tasks only: the provider balancing I
did by hand was attention work. A quota failure parks the task until its
window resets (Section [4](#4-the-attention-model)), and parked time counts in the attention
accounting only when the operator acts on it or a card is raised because no
reset is known. Routing on task class, quality, latency, and cost waits
for Phase 3 and draws on the same records.

## 9. Comprehension

Comprehension is a first-class attention concern. Agents produce more text than
anyone reads, and unread text pushes the human out of the loop. So a card is
judged by whether it enables a fast, informed decision. The unit of
presentation is the decision card. Presentation order is normative, not a
rendering preference.

### Layering

A card presents at most four layers, in this order. The per-item-type table
below governs which layers each type carries:

1. **The ask and the facts**: `requested_decision`, the item's recommendation
   when one exists (Section [4](#4-the-attention-model)), and deterministic card facts (verdicts, diff
   stats, counts, digests, timing). Facts are daemon-produced only (Section
   [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)). A recommendation renders in its source register only after its
   Section [4](#4-the-attention-model) source-specific provenance has been revalidated. A `daemon_policy`
   recommendation renders as a card fact. An `agent_judgment` recommendation
   renders as a labeled proposal. A `project_policy` recommendation renders
   citing its exact policy key and digest. A card that carries a recommendation
   leads with it and its reason, ahead of secondary actions and evidence.
   `finding_adjudication` is the one exception (revision 78): its finding
   cards lead, and the item's recommendation sits with the batch action below
   them (the per-item-type table).
2. **The summary**: what happened, why, and what remains open, with uncertainty
   preserved. It is absorbable in seconds. It is a labeled agent claim and is
   present only where the card concerns agent work. A purely mechanical card
   (`system_health`) carries daemon facts alone. On `ready_for_final_review`
   the layer also carries the review guide, whose excerpt text is a daemon
   fact (Summary Provenance).
3. **Evidence**: the `evidence_snapshot` packet (Section [5.15](#515-evidence-and-images)). Evidence
   precedes any long-form agent text.
4. **Drill-down**: full artifacts, full specifications and diffs, and
   transcript pointers (Section [8](#8-observability-and-optimization-telemetry)).

**Decision-first order on four card types (revision 78).** On
`agent_question`, `ready_for_final_review`, `review_dispute`, and
`finding_adjudication`, the layer 1 facts split into two groups:

- **Verdicts, exceptions, and decision restrictions stay visible ahead of the
  actions.** A stale state, a degraded or waived result, a
  missing decision capability, an action's consequence, and a commit-plan
  notice never fold into a disclosure.
- **Routine technical coordinates may fold into a named disclosure, which may
  sit below the actions.** These are the run, round, and binding identifiers
  and digests that locate the decision without changing it.

A group that mixes the two is split, never folded whole. Every folded fact
stays reachable from the card by pointer, keyboard, touch, and VoiceOver.
Every other item type keeps all its layer 1 facts ahead of its actions; the
item's `reason` follows its own rule, next (revision 82).

**Where an item's `reason` renders (revision 82).** On every item type, the
card draws the `reason` (Section [4](#4-the-attention-model)) in one of three places. The test is
what the rest of the card already says ahead of its actions, and it reads the
item, not only its type:

- **Ahead of the actions, under the ask where the card draws one.** This is
  the default. It is required whenever the reason says something that nothing
  else ahead of the actions says, and whenever the test cannot be decided for
  the item.
- **In a named disclosure, *Recorded Context*, which may sit below the
  actions.** Only when the card already says, ahead of the actions,
  everything the reason says. The card's lead, a typed fact, or a revalidated
  recommendation can say it. A labeled claim can say it only for reason text
  the agent wrote.
- **Off the card face, in the card's details alone.** Under the same
  condition. Whether such a card draws the disclosure is a presentation
  choice: neither placement is ahead of the actions, and the details carry
  the reason either way. For example, a card that renders its reason as a
  labeled claim, because the agent wrote it, needs no disclosure that repeats
  the claim.

An item that lacks the lead, the typed fact, the claim, or the revalidated
recommendation that would say what its reason says keeps the reason ahead of
the actions. A reason that carries a stale state, a degraded
or waived result, a missing decision capability, an action's consequence, or
a commit-plan notice is neither folded nor left to the details, unless the
card's lead, a typed fact, or a revalidated recommendation states the same
notice ahead of the actions. A machine-readable binding payload that the
daemon embeds in a reason for its own reconstruction, such as a `Binding:`
JSON line, is not a statement to the reader: it need not be drawn ahead of
the actions, and the details carry it. Summary Provenance still governs
reason text the agent wrote, which renders as a labeled claim wherever the
card draws it. The card's on-demand details always carry the full reason,
reachable from the card by pointer, keyboard, touch, and VoiceOver. This rule
moves only the reason; it folds no typed fact.

A client renders only the requested decisions it can faithfully collect and
execute. An action outside the client's capability is omitted from the action
surface and recorded in the drill-down layer. So an audit still shows what the
daemon asked. When no faithful response is within the client's capability, the
card says explicitly that the decision cannot be taken on this client and that
the item stays open. An unimplemented action is never rendered as a disabled
control, and roadmap language never appears in card copy.

Three digests are required wherever their content appears:

- **Change summaries** for candidate diffs: what changed and why, rendered
  before the diff itself.
- **Plan altitude**: summaries and key questions high, detail lower. Altitude
  becomes enforced structure once plans become structured artifacts. Until then
  it is prompt-level convention.
- **Digested review feedback**: findings grouped by disposition, dissent
  preserved. A digest never silently drops an unresolved or
  low-confidence-classified finding (Section [7](#7-review-policy)).

### Presentation per Item Type

Actions and lifecycle live in Section [4](#4-the-attention-model); presentation is specified here.

| Item type | Leads with | Below |
| --- | --- | --- |
| `spec_approval` | The ask and a plan-altitude summary: intent, then key questions and decisions. A revision leads with the diff-from-last-reviewed summary and claimed addressals mapped to prior comments. For a task bound to an issue: that the public plan posts to the issue's specification comment without waiting for the decision, when the repository's trust profile allows it, and approving marks the comment approved, with the public plan or a note that only the daemon's frame shows. | Full specification and full diff. |
| `review_diminishing_returns` | Daemon facts: rounds, finding-rate trend, diff growth, cost so far; the drift verdict and reversal list when the item carries one. Agent claim: what remains. | Per-finding list. |
| `review_dispute` | The disputed finding with both positions side by side when the snapshot carries both. Dissent is the content; it is never summarized away. When the snapshot carries one claim (revision 78), the card leads with that claim and its Unverified label and shows no second position. It never implies an argument the snapshot lacks, and Approve keeps its Section [4](#4-the-attention-model) meaning. | Code context and the full thread. |
| `finding_adjudication` | One card per finding (revision 78). Each card shows together the finding's exact message, its proposed route, and the route's producer label; the message and the route keep their separate daemon and model registers. Below the cards, the batch action Accept all dispositions carries the item's recommendation in its source register and states its scope: every proposed route in the bound batch. | In each finding card's own disclosure: that finding's rationale and its binding and containment facts, then its assumptions, cited repository instructions, alternatives with consequences, and gating questions. Every rationale and fact stays reachable there. Then the full artifact and code context. |
| `execution_failure` | Daemon facts: failure class and failing step. Labeled diagnostic claim: probable cause. | Log excerpt and transcript pointer. |
| `agent_question` | The question as a labeled agent claim, self-contained: what is blocked and any enumerated options. Answering never requires the transcript. | The agent's supporting context. |
| `publish_blocked` | The trust rule that failed (daemon fact). | The failing artifact or scan detail. |
| `ready_for_final_review` | The ask, a labeled change summary, then the review guide when the run wrote one: ordered stops whose prose is a labeled claim, each excerpt's text a daemon fact read from the imported commit or its base (Summary Provenance). Then daemon verification verdicts with diff stats. Then View PR, when the client supports it (revision 78). View PR is navigation: it never resolves the item, and capability filtering still decides whether it renders. | Digested review history and the run's outcome list (revision 128): each follow-up issue or issue comment the run filed, posted, or proposed and where it stands, with the reason one ended refused, capped, or uncertain, and each finding it declined or deferred with its reason as a labeled claim. Then the evidence packet and the routine bindings. |
| `task_proposal` | One line per candidate: intent plus expected cost and scope facts. | Full proposal artifact; “start with changes” shows the revised-digest diff. |
| `effect_proposal` | The requested effect as a daemon fact from the validated artifact (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)): kind, daemon-resolved target, and bounded parameters. Agent cost, safety, and scope assertions are labeled claims, never merged into the fact line. | Full proposal artifact; “approve with changes” shows the revised-digest diff. |
| `system_health` | The diagnostic fact and the unattended capability it impairs. The card opens from the clients' System Health settings pane, not the inbox. | Doctor output. |

### Summary Provenance

Two content classes, two producers:

1. Every objective assertion in the ask-and-facts layer is a daemon-produced
   card fact (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)). A false or stale card fact is a mechanical
   false-ready (Section [12](#12-exit-criteria-definitions)).
2. Every judgment summary (the summary layer, change summaries, plan
   altitude, digested feedback) is `producer_class: agent`, carried in
   `agent_claims`, and rendered as a labeled claim. It never enters
   `evidence_snapshot` (Section [5.15](#515-evidence-and-images)).

The same labeling covers any agent prose a card leads with, such as an agent's
question or a proposal's intent line. It renders as a labeled claim, never as
unlabeled authoritative text.

The **review guide** on `ready_for_final_review` (revision 112) lists the
places in the change where the operator's judgment matters, in the order the
change is understood, each pointing at the code it concerns. It is a
reserved, launcher-declared labeled claim like the summary: its prose is
`producer_class: agent`, provenance-bound to its `agent_claims` entry, and it
never enters `evidence_snapshot`. Its size is bounded so that it reads as
summary-layer prose, not long-form agent text. It is bound to the candidate
head it was written against. A head change supersedes the ready item, and
Section [5.15](#515-evidence-and-images) rule 2 invalidates head-bound evidence, so a re-entered or
remediated candidate brings its own guide or none, and no guide outlives its
head. Each excerpt's text is a daemon fact, held to the same rule as a card
fact: the agent supplies a location and a caption, never code text, and the
daemon reads the lines from the imported commit, or from its base for
removed code. An excerpt the daemon cannot read renders as unresolved, never
as agent-supplied code. A guide is optional: a missing one never blocks a
ready item. A guide over a size bound is trimmed to the bound, never refused
(revision 124): the daemon keeps what fits, cuts the rest, and records each
cut on the item, so the card says the guide was trimmed. A guide too large
to read at all is left out, and the item says so. Credential screening
reads the guide as written, so it covers what a trim cuts, and reads a guide
left out as it reads any other evidence. A malformed guide is still invalid
evidence and fails the import closed.

In Phase 1 the summarizer is the stage agent whose work the card concerns,
labeled with its `producer_invocation_id`. On every item type (revision 82),
a summary's or leading claim's invocation ID, the claim's own digest, and
its original rendering may sit in source details beside it, reachable by
pointer, keyboard, touch, and VoiceOver; the producer or Unverified label
stays next to the prose. The sentence that explains the Unverified label may open on
demand on every item type, from one control per card (revision 82). The
producer or Unverified label itself stays visible beside each claim, and the
explanation stays reachable by pointer, keyboard, touch, and VoiceOver. An
independent invocation would still be `producer_class: agent`. So
independence buys no trust-class upgrade, only resistance to self-serving
framing. Composition bounds that risk instead.
A summary may not assert a verifiable fact except by citing the daemon fact or
linking the artifact digest it compresses. Every summary is itself a trust
surface: producer identified, uncertainty and dissent preserved, evidence
linked.

A labeled summary that its cited evidence contradicts is a **comprehension
defect**: sampled decision audits find it, and Section [8](#8-observability-and-optimization-telemetry) telemetry records it.
It is not a Section [12](#12-exit-criteria-definitions) false-ready (claims are claims), but recurring
contradictions promote summarization to an independent briefer invocation
(Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)) that is blind to the implementer's rationale. The claim contract
carries a renderable inline text carrier, `domain.ClaimText`, which recipe v1
already reads; the earlier requirement for a new carrier is met, so the summary
layer needs no further carrier contract change. The publication author's prose
(Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry))
rides its own advisory publication-authoring artifact, schema-validated and
producer-labeled like any explain-site output and kept in the advisory store;
the briefer, when it lands, reuses the existing `ClaimText` carrier rather than a
new one.

### Measurement

- Open-to-decision time per item type (median), against the passive Phase 1A
  baseline. It must not degrade as evidence volume grows.
- Reversal rate: decisions later reversed or work returned after approval.
- Drill-down rate: the fraction of decisions made without opening the
  drill-down layer. A health signal, never a target. Hiding detail games it
  trivially.
- Recommendation override rate: the fraction of recommendation-bearing
  decisions resolved by a non-recommended action, broken out by item type and
  recommendation source. A decision is a forced override only when its
  revalidated Section [5.14](#514-client-synchronization-and-conversations) `DecisionActionSurface` omitted the recommended
  action. Forced overrides are stratified separately and never counted in this
  rate. A decision whose surface is missing or cannot be revalidated is
  unclassified and excluded from both rates, never inferred as voluntary or
  forced. A calibration signal on recommendation quality, never a target in
  either direction.
- Comprehension-defect count from sampled audits: the target is zero;
  occurrences are recorded; the tolerance is not zero.
- Normalization by volume and risk: rates are compared against the period's
  workload, never as raw counts.
- Maintenance accounting: time and CI spend consumed operating and
  maintaining Freeside itself are recorded and netted against the return;
  per-run cost telemetry remains Section [8](#8-observability-and-optimization-telemetry).

Speed counts only alongside correctness: an open-to-decision improvement is
claimed only with the reversal rate, the comprehension-defect count, and
Section [12](#12-exit-criteria-definitions) substantive false-ready held level or better.

### Document Change Discipline

Plan changes are gated by materiality:

- Wording and clarification changes are recorded but do not interrupt work.
- Material changes require the plan-change gate.
- The materiality rules are themselves control-plane policy.

The plan records what Freeside commits to, not how it does it. Mechanism
such as record fields, reader lists, and per-unit acceptance lives at its
point of use: package documentation, component READMEs, issue contracts, and
decision notes. Moving mechanism out while the commitment stays in the plan
is a wording change, and the moved text lands at its destination in the same
change unless the destination already says it. The test, the full in and out lists, and the size check are in
[AGENTS.md](../AGENTS.md) (Document Gating, What Belongs in the Plan); the
plan doesn't restate them, so the two can't drift.

Decision notes are selective and mandatory only for the classes listed in
`AGENTS.md`. The issue tracker, not decision notes, owns active work state.
Briefings and querying are deferred to Phase 3 and added only if demanded.

## 10. Operations and Onboarding

Build the installer only after the underlying interfaces survive real use. The
`freesided` binary provides:

| Command | Function |
| --- | --- |
| `freesided setup` | Performs installation. On the Mac-first path, the operator app registers the daemon LaunchAgent (Section [5.2](#52-the-daemon-and-its-supervisor)) and no step is privileged. When a hardened deployment needs privileged steps (user creation, LaunchDaemon installation), they run through a narrow elevation helper. The daemon never retains root. |
| `freesided onboard <repo>` | Resolves the selected GitHub App installation, creates the trust profile, attests effective authority for one-time human review, detects the verification recipe, invokes the proven reusable project-image builder, and seeds the project's admitted-image pointer (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)), or, for a project in cordoned mode with no project image, onboards it without the image builder and approves its recipe by its own digest (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Golden Agent and Project Images; revisions 137 and 150); it reuses the pointed-to image instead when that image serves the commit (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Reuse across compatible commits), and a re-review whose profile digest and image are unchanged completes without a new approval. If the installation, organization approval, or repository selection is missing, onboarding records a bounded pending-install-or-expansion intent before routing the operator into GitHub's native flow, then polls. A callback or `--resume` reopens the same review after approval. |
| `freesided doctor` | Checks conformance, the workspace-handoff gate, checkpoint encryption, backup age, artifact closure, restore-test age, from 1B.1, stored-credential integrity (a truncation and corruption probe; for an Antigravity enrollment, the sign-in check that reads no credential, (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A Sign-In the CLI Holds)), and, from 1B.2, the image-upkeep backstop check (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)); the probe rules follow the table. |
| `freesided auth add`, `auth adopt`, `auth list`, `auth doctor`, `auth re-enroll`, `auth disable`, `auth enable` | Guided identity and enrollment lifecycle (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)); each subcommand's rules follow the table. |
| `freesided submit` | Creates a new task, specification workflow, campaign, and reserved implementation run for each deliberate submission. Only explicit manual Retry reuses a saved submission identity and its original inputs. The `submit_task` client command uses the same acceptance primitives. |
| `freesided reattempt --task <task>`, `--parent-run <run>`, or `--campaign <campaign>` | Requires an operator reason and allocates the campaign's next attempt from an already approved specification. The task selector resolves to the task's current campaign and its exact parent run; it refuses a live parent. Before approval, the task selector instead retries a specification invocation that ended failed, canceled, or lost: one more iteration of the same specification run with the same inputs, counted against the iteration budget, creating no run, campaign, or task. |
| `freesided resume --task <task>` or `--run <run>` | Reattaches observation to one exact non-terminal run without creating any identity. The task selector resolves to its current run. It refuses terminal runs and points to `reattempt`. |

**`freesided doctor` probe rules (revision 80).** Codex account facts extend
the integrity report by locally decoding the access-only snapshot as Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency) specifies. No
app-server, network request, or refresh is needed to read those stored claims.
The #866 spike's negative result retires the proposed app-server account
probe; it does not block this local read. Until #868 implements that read,
doctor reports integrity alone. Replan #868 after this plan revision merges.

Probe results are observation (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)). They file `advisory`
`system_health` items and proposals, feed the operator-facing profile
projection's display fields, and nothing else reads them. It runs on a schedule
and files `system_health` items.

**Usage collection rules (revisions 77 and 80).** A separate network read collects
usage observations (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), usage observation) where the provider
exposes them to the enrollment's credential. Each provider's collection path
is a pinned-build empirical contract that its usage spike settles before its
collector ships, and a provider that cannot be observed with the supported
credential reports `unsupported`, never a guess. Claude's spike found no
separate read under the setup token, so Claude's readings come from the
writer turn's own usage answer under the collector's enrollment: its collector
makes no request of its own, and a pool's readings are as current as its
collector's last writer turn. Collection runs on the
doctor's schedule, after a run reports a provider rate-limit event, on an
operator's manual refresh from `freesided auth doctor` or a client, and once
after a window's expected reset. Reassigning a pool's collector is likewise an
auth command and a client control on the account usage view: an explicit
operator action, recorded like the refresh, and the only way the collector
changes (the contract unit names the command). A reading keeps its own observation time; past
its reset time or its refresh age it shows as stale with that time, never as
replenished. A refresh that fails or is throttled keeps the last readings and
their times, backs off before the next attempt, and reports the failure as
the pool's refresh status beside the readings; it never collects through
another enrollment instead, because the pool's collector changes only by
operator reassignment (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), usage observation).
Concurrent refresh requests for one pool join one in-flight collection. A
full response from the collector replaces the pool's window set: a window the
response no longer reports is dropped, not kept as stale. A partial update, such as a provider
event that names one window, updates that window's reading and freshness and
leaves the others untouched. A reading collected under an enrollment generation that has
since been replaced is discarded, never attributed to the successor.
Collection never redeems a reset credit, writes the auth store, or performs
a refresh that could change a credential outside the mutation lease. It runs
against the read-only access-only snapshot, with no refresh token, under
`provider_only` egress. A tokenless refresh attempt that egress blocks is
tolerated as an unsuccessful attempt, not counted as credential mutation or a
successful usage observation. Record it and schedule around it; do not widen
egress or supply a refresh token to make collection succeed. Credential
renewal remains the separate lease-held operation. An Antigravity reading is
the exception: it runs the CLI's own usage read on the read-only home, which
may renew in memory (unmeasured) and never writes the store (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
Sign-In the CLI Holds).

The pinned Codex usage read (`account/rateLimits/read`) calls the CLI's
self-refreshing authentication path. Launch collection only when the access
token has comfortably more than five minutes left: the margin must cover the
bounded invocation and clock skew, so it stays outside the proactive-refresh
window throughout collection. Missing, invalid, or insufficient lifetime
defers collection and retains the prior readings and their observation times;
it never triggers credential renewal from the collector. This guard schedules
observation only, not execution admission. #1714 must measure fresh and
near-expiry cases, pin the margin and deadline, and prove the snapshot and
egress backstops before the collector ships. Its usage responses and update
notifications need their own evidence; #866's account results do not prove them.

**`freesided auth` subcommand rules.** `auth doctor` ships with the
account-facts unit (#868), replanned under revision 80 after the #866 negative result, never
with the enrollment unit.

`add` enrolls one harness client against one route for a new or existing
`AuthIdentity`. It creates a `ClientEnrollment` with its sanitized single-route
store and initial generation. The transaction records the enrolled mode and the
account binding that `re-enroll` later compares against, under the identity's
lease. It refuses when the store cannot yield that binding, so an expired or
corrupt store is enrolled as a new identity rather than adopted.

- For Codex, it packages the import, rotate, and snapshot sequence that
  `enroll-codex` exposes as separate required flags.
- For Claude, it captures a setup token interactively. It validates the token's
  length and performs an auth check before storing it (the truncation class the
  1B.1 integrity probe detects), and keeps the token out of argv, shell history,
  logs, and client responses.
- For pi, it captures the ChatGPT login into a one-entry store and performs a
  daemon-driven refresh before accepting it.
- For Antigravity, the owner signs in through the CLI's own flow, in a guest
  that holds the home volume alone, and the operator names the account,
  since no interface names it. No daemon transaction writes the credential,
  so `add` takes the operator's binding rather than refusing for one the
  store can't yield. The CLI's full-screen interface never runs on the home,
  because it can widen workspace trust for every later run (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
  Sign-In the CLI Holds).

`adopt` is the cutover command: it adopts each interim identity's store as an
enrollment and emits the proposed baseline patch (agents and deployment
lineup) for the operator to commit. It never writes the tree.

`list` shows identities and their enrollments with the masked label. `doctor`
runs the account probe for one identity on demand once #868 lands.

`re-enroll` replaces one enrollment's credential through the daemon-owned
transaction. It runs while no execution can use the identity, and for the same
account only. Where the provider exposes an account identity (Codex, pi), the
transaction compares the incoming credential's account against the one recorded
at enrollment. It does so authoritatively and independent of the probe, and it
refuses a mismatch. Where it does not (the Claude floor), the operator attests
same-account and the attestation is recorded. Every re-enrollment appends a
generation, so later records show the credential changed. A different account is
a new identity, never a re-enrollment. An Antigravity re-enrollment is a new
sign-in through the CLI's own flow, with the operator attesting the same
account; no daemon transaction replaces the credential, and the sign-in ends
the enrollment's standing approval (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
Sign-In the CLI Holds).

`disable` sets the identity's `enabled` off, withdrawing every agent on it from
selection without touching credentials, and `enable` reverses it.

The project-image builder is an internal primitive, not an onboarding-only
implementation. Phase 1A proves that primitive by hand against the selected
repository before the first real run. Then, after the run path has survived
real use, `freesided onboard` packages the same primitive. Onboarding must not
carry a second image builder or a second copy of recipe semantics. A project
with no project image onboards without the builder, and its recipe keeps the
same semantics and approval (revision 137).

The operator client installs Mac-first: a locally built, personal-team-signed
FreesideMac with a direct install-and-update script, an icon from the Section
[15](#15-naming-and-references) visual identity, and real device pairing land with 1B's first wave (Section
[11](#11-roadmap-build-order-and-coordination)). The iOS client follows mid-1B under free provisioning. The paid Apple
Developer Program waits until APNs arrives in Phase 2, because client
correctness never depends on push (Section [5.14](#514-client-synchronization-and-conversations)).

From revision 27, the Mac app on the daemon host also owns the local daemon's
lifecycle (Section [5.2](#52-the-daemon-and-its-supervisor)). It registers the LaunchAgent and reads the daemon's
published readiness file. It also carries a menu bar presence that shows
liveness and version, with start and stop through launchd. The menu bar is the
out-of-band surface for the one failure the attention system cannot report: a
dead daemon. Richer operational state on that surface (doctor results, the 1B.1
signals) layers on in later waves.

### Environments: Prod, Dev, and Ephemeral

Freeside develops Freeside, so a daemon started for testing runs on the same
host as the operator's real deployment. From revision 69 every Freeside
instance belongs to exactly one environment tier, and the tier fixes which
paths, ports, labels, and credentials the instance may use. Before this,
production was a set of hard-coded paths, a port, and a launchd label, and
nothing kept a development or agent process off them. A test daemon handed a
production path could overwrite production's readiness file, inherit its
GitHub App credentials, or block its restart under launchd `KeepAlive`. The
per-database lock refuses a second daemon on the same `-db` and nothing else.

- **`prod`:** one instance, launchd-supervised (Section [5.2](#52-the-daemon-and-its-supervisor)): the operator's
  real deployment, and where real work runs. It starts executing when its
  stored settings (Settings below) say so and its checks pass, and launchd
  keeps it running across updates and crashes (revision 125; not built yet,
  Stage 1 of tracker #3201). It serves every onboarded project: a project is
  a stored record, and adding one is onboarding, never a new state root or
  a second process (revision 125; built by #3213, Stage 2 of tracker #3201).
  Until Stage 1 lands, the installed `prod` runs no driver, and real work
  runs only in the deputy's attended run below.
- **`dev`:** one instance, launchd-supervised: the operator's own development
  install. It coexists with `prod` and shares none of its identifiers.
- **`ephemeral`:** any number of instances, unsupervised: a foreground run per
  worktree or `mktemp -d` root, listening on `127.0.0.1:0` by default, with no
  launchd registration and no installed app bundle. Agents run this tier and
  no other, apart from the `prod` commands an owner's delegation covers
  (Rules below; revisions 139, 147, and 156). The operator's attended run of an
  unreleased build (`freesided deputy`) is also `ephemeral`; it shares the
  `prod` App's publication authority under Rules below.
  A debug app build is `ephemeral`.

**Derived identifiers.** `prod` and `dev` derive the identifiers below from
the tier, so no caller chooses those paths. The state root is the parent of
both the publication authority state directory and the credentials
directory. `freesided onboard`'s `-state-dir` is the GitHub App authority
state directory (the daemon's `-publication-state-dir`, not its
`-state-dir`), and onboard defaults its credentials directory to the
`credentials` sibling of that directory. The table puts the authority state
directory at `<root>/daemon/`, so the default lands on `<root>/credentials/`;
a root one level lower would leave the credentials outside it.

| Identifier | `prod` | `dev` |
| --- | --- | --- |
| State root | `~/Library/Application Support/Freeside/` | `~/Library/Application Support/Freeside Dev/` |
| Daemon state directory (`-state-dir`) | `<root>/daemon/` | `<root>/daemon/` |
| Publication authority state directory (daemon `-publication-state-dir`, onboard `-state-dir`) | `<root>/daemon/` | `<root>/daemon/` |
| Database (`-db`) | `<root>/daemon/freeside.db` | `<root>/daemon/freeside.db` |
| Readiness file | `<root>/daemon/readiness.json` | `<root>/daemon/readiness.json` |
| Daemon log | `<root>/daemon/freesided.log` | `<root>/daemon/freesided.log` |
| Credentials directory | `<root>/credentials/` | `<root>/credentials/` |
| launchd label | `ai.freeside.daemon` | `ai.freeside.daemon.dev` |
| Bundled LaunchAgent plist | `ai.freeside.daemon.plist` | `ai.freeside.daemon.dev.plist` |
| App bundle ID | `ai.freeside.app.macos` | `ai.freeside.app.macos.dev` |
| Display name | Freeside | Freeside Dev |
| Listen port | `7331` | `7332` |

**Debug app identity.** The `FreesideMac` scheme's Debug build, which serves
dev-work `ephemeral` runs, uses bundle ID `ai.freeside.app.macos.ephemeral`,
so it shares no preferences, LaunchServices registration, or Keychain access
group with an installed app. The `FreesideMacProd` scheme's prod-attached
Debug build keeps `ai.freeside.app.macos`, because it drives the `prod`
LaunchAgent.

The listen address follows the Section [5.2](#52-the-daemon-and-its-supervisor) reachability contract in both
supervised tiers: loopback, or the exact verified Tailscale-owned address
with its loopback twin on the same port. The same-host app always connects
over loopback, so its daemon URL is `http://127.0.0.1:<port>` either way.

Two more stores split with the root without a row of their own, because both
sit beside the database: the ntfy device-topic key (`<db>.ntfy-topic.key`)
and the local encrypted checkpoints of Section [5.10](#510-coherent-backup-encrypted-checkpoints). They stay separate only
while the database stays inside its tier's state root.

`ephemeral` derives nothing. The caller supplies `-db`, `-state-dir`,
`-listen`, and every credential root, and puts the database and state
directory under one caller-owned root (a worktree subdirectory or a
`mktemp -d` directory), so the topic key, checkpoints, and readiness file
stay with that run.

**Resolution.**

- **App:** the `FREESIDE_ENV` environment variable, then the installed
  bundle's `FreesideEnvironment` Info.plist key, then the build
  configuration: a `DEBUG` build is `ephemeral`, a release build is `prod`.
- **Daemon:** the `-environment` flag. A missing flag means `ephemeral`, so a
  bare run never assumes a supervised identity; the bundled LaunchAgent plists
  pass `-environment prod` or `-environment dev` explicitly.
- **Unknown values fail at launch** in both resolvers.

**Settings** (revision 125; not built yet, Stage 1 of tracker #3201). An
instance's run settings live in its store, in three scopes: instance (host
and build), identity (agents and credentials, already stored; Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency)), and project,
one record per onboarded project. Keeping a setting in the store changes
where it lives, not who may change it: a setting that carries authority
still changes only through the path Section
[5.8](#58-control-plane-trust) gives it. A task binds the
settings revisions it was admitted under, so a later edit changes only later
tasks. One exception always wins: each gate re-checks stored authority
against current policy, so an edit to authority, such as a project's path
allowlist, ward-mode approved recipe, or publication repository, can stop an
in-flight task at its next gate (Stage 2 of tracker #3201; revision 160). The
gates read a project's path allowlist, ward-mode approved recipe, and
publication repository from its current settings, so such an edit applies with
no restart. On a daemon that executes, the per-repository loops a
repository edit moves, and readiness, follow within a minute for a project
without a project image, and turning such a project on or off applies in
the same pass; for a project with a project image they still follow at the
daemon's next start. These
scopes are not the Workflow settings layers of Section
[3.2](#32-the-interruption-budget), which resolve a run's workflow policy.

**Rules.**

- **Production publication credentials stay in `prod`, except in a deputy
  run.** A `dev` or `ephemeral` instance starts with no publication
  credentials: its `-publication-credentials-dir` and onboard
  `-credentials-dir` resolve under its own root, which starts empty. Test and
  agent instances never hold the `prod` GitHub App's credentials. The one
  exception is the deputy's attended run of an unreleased build
  (`freesided deputy`, which phase-exit runs use), because it does real work
  and publishes as the real App. It uses `prod`'s own publication authority
  state directory and credentials directory (`<root>/daemon/` and
  `<root>/credentials/` in the table), never a copy, and only while it holds
  the production rig lease. The App's trusted installations, pending
  envelope, and janitor journal live in those directories, so a copy would be
  a second authority for one App (GitHub App Agent Identity below). This holds
  whether or not `prod` itself publishes: `prod`'s directories are where the
  App's single authority lives. Until Stage 1 of tracker #3201 lands, `prod`
  never publishes.
  **The App authority never has two holders at once, and the daemon enforces
  that** (revision 125; Stage 1 of tracker #3201). Pausing
  `prod` (Section [5.2](#52-the-daemon-and-its-supervisor), Execution pause)
  before a deputy run is the operator's procedure, or a delegated proof
  session's (below; revision 139). A paused `prod` keeps
  running for the whole run, but without a driver, and a driverless `prod`
  never opens those directories. A deputy refuses while `prod` reports that
  it is executing: it checks the loaded `prod` once it holds the lease and
  enables execution only when `prod` reports that it is not executing or is
  not running, and a `prod` that does not answer that read fails the check.
  A `prod` that starts while a production rig lease, live or stale, exists
  runs no driver and serves without one. Beneath these start-time checks,
  every process that opens those directories first takes one single-writer
  lock, so the two holders are refused even when the checks race (#3204).
  The supervised `dev`
  label is unaffected. A deputy's build must read and write the authority
  and janitor journal formats that the installed `prod` build accepts. The
  daemon enforces the exception (#1583): its `-prod-app-authority` flag
  admits exactly those two directories, only with a live production rig
  lease, only when the installed `prod` daemon reports that it accepts
  every format this build writes, and only when a running `prod` reports
  `disabled`.
  The path rules fix where credentials live, not whose they are, so outside
  those directories this rule is operator discipline, not a check.
- **A non-prod instance never names a prod root.** Provider credentials are
  explicit paths, not derived: the Codex auth stores take `-auth-store-root`
  and `-input-root`, and `freesided setup` takes `-config-dir`. None of them,
  nor any other path flag, may resolve under the `prod` state root from a
  `dev` or `ephemeral` instance. The one exception is the pair of App
  directories above, named by a deputy run that holds the rig lease; no
  other `prod` path.
- **Host-side runners are `ephemeral` only.** A runner class that executes on
  the host rather than in a ward runs only under the `attended_dev` operating
  mode (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes))
  and only in an `ephemeral` instance. Three are exceptions, each admitted in
  `unattended` under its own conformance and in every instance tier: the
  macOS verification executor (Section
  [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), macOS
  Execution), which holds no credential, runs no agent, and runs on the
  daemon's host; the cordoned class (Section
  [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
  Runs; revisions 134, 137, 150, and 155), which runs every role's cordoned
  launch and every cordoned check on any eligible host (the daemon's or an
  extra one); and an
  uncordoned run, admitted only on an extra host whose run account isn't
  the daemon owner's, on a proof of its own (revision 137). Because `prod`,
  `dev`, and `ephemeral` instances share the daemon's host and its owner's
  account, and every instance's runs share an extra host's run account, the
  cordon denies a run every instance's state on the host, not only its own
  instance's.
- **Supervised tiers keep fixed ports.** The app keys its Keychain device
  credential by a hash of the daemon URL, so moving a supervised port orphans
  the pairing. `ephemeral` listens on port `0` by default and pairs afresh on
  each root: it keeps its credential beside the daemon's state, never in the
  Keychain, so a restart on the same root and port keeps the pairing and a
  new root needs a new one. It may take an explicit fixed nonzero port when a paired client
  must reach the run (the deputy's `listen` setting pins its listener for
  the specification-approval gate), but never `7331` or `7332`, the supervised
  tiers' ports.
- **Only `prod` carries a remote backup destination.** A Section [5.10](#510-coherent-backup-encrypted-checkpoints)
  `BackupPolicy.destination` is allowed in `prod` alone; every tier keeps its
  local checkpoints under its own root.
- **Supervised tiers hold their database exclusively.** `prod` and `dev` open
  their database with `locking_mode=EXCLUSIVE` for as long as the daemon
  runs, so no other SQLite connection, `sqlite3` included, can use the
  live database. The lock binds SQLite clients only; it does not stop a
  process that copies or edits the file directly. It also lapses briefly if
  the store replaces its connection after a driver error, until the new
  connection opens.
  `ephemeral` keeps normal locking for tests and scratch runs. Freeside's own
  direct-store commands open the file only while they hold the daemon lock.
  While a daemon runs, `freesided follow`, `submit`, `approve-shadow-review`,
  `comprehension`, and the other store commands send their work over the
  daemon's control socket instead, and commands that need the daemon
  stopped, such as `renew-codex`, `rig`, and `preflight`'s database checks,
  refuse. To inspect a live supervised database, `freesided snapshot` writes
  an owner-only copy for offline `sqlite3` use.
- **Production lifecycle control has three sanctioned paths, and a
  delegated proof session a fourth** (next rule). The installer remains the
  first: `prod` adopts a merged daemon change when the operator, or a
  delegated proof session, re-runs `app/scripts/install-mac-app.sh
  --daemon-path ...`. The control plane's daemon has no self-updater: the
  operator or a delegated proof session starts every update of it.
  An execution host must run the daemon's launcher build (the host launcher's
  source closure), which the fleet repository installs where no run can write
  it: a host stays eligible across daemon changes outside that closure, and a
  host on another launcher build is ineligible until the fleet updates it
  (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
  Execution Hosts; revisions 137 and 159).
  The installer drains through the daemon before it swaps the bundle (Section
  [5.2](#52-the-daemon-and-its-supervisor), Update drain; revision 116). That drain is not built yet (tracker
  #3113): today the installer's re-run restarts the daemon with no drain.
  The installed app's `daemon start|stop|status` command is the
  second, and it is the operator's, or a delegated proof session's (next
  rule). No procedure names it for a script: since #2080 a deputy run
  leaves `prod` running. The third is `freesided execution pause` and
  `execution resume`, which the operator or a delegated proof session
  runs and which make the daemon exit itself to be restarted
  (Section [5.2](#52-the-daemon-and-its-supervisor), Execution pause;
  revision 125; Stage 1 of tracker #3201). Outside a delegation, tests,
  scripts, and agents never stop, unload, or re-register
  `ai.freeside.daemon`; a delegated session acts on it only through the
  commands its delegation covers, whose kill of the daemon for launchd to
  restart is the fourth path.
- **The owner may delegate `prod`'s lifecycle commands, and the `prod`
  commands that set up, submit, and watch a proof run, to a proof session
  for one run** (revisions 139, 147, and 156). The owner grants it in
  their own words in that run's session. Nothing else grants it: not an
  issue, a label, a tracker line, or an earlier run's grant. It ends when
  the run's close-out is recorded or the session ends, whichever comes
  first. It covers a closed list, each item acting on `prod` on the daemon's host:
  the installer, from a build of a default-branch commit; the installed
  app's `daemon start|stop|status`; killing the `prod` daemon process with
  `TERM` for launchd to restart, or with `KILL` for a crash step the
  proof's contract names, each by a fixed pattern that matches only the
  daemon launchd started and only when exactly one process matches;
  `freesided execution pause`, `resume`, and `status`; a backup of `prod`'s database; a restart of the Apple
  `container` service; and, against `prod`'s database, `freesided settings
  set` and `settings set -clear` for the sections the proof's contract
  names, `execution-host-count set` and `clear`, `set-pool-limit`, `submit`
  of a new task for the issues the owner or the proof's contract names,
  and the read-only `settings show`, `inspect`, `auth list`, and
  `execution-host list`. It never covers approving changed trusted content
  (`freesided onboard` and the onboarding approval, including a `settings
set` of a project's ward-mode approved recipe or recipe binding, which approves
a recipe as onboarding does; revision 160), merging real-work pull requests, exit
  dispositions, the go-ahead to change `prod` or to submit, or the choice
  of which issues to submit. Because the list is closed, it covers nothing
  it doesn't name: no kill by process ID; no other command against `prod`'s
  database, including every `auth` command but `auth list`, `renew-codex`,
  `rig recover`, `execution-host add` and `remove`, `settings import`, and
  `submit` with `-replace`, `-retry-submission-id`, `-task-line`, or
  `-attach`; no `execution-host public-key`; no direct
  `launchctl`; no edit under `prod`'s state root; nothing on the `dev` tier
  or a physical device. The installer's default-branch build, that
  exactly one process matches a kill's pattern, and that a settings
  section, a submitted issue, or a crash step is one the contract or the
  owner names, are the session's to check, since a permission rule
  matches a command's text, not what it builds or means. Before its first command
  that changes `prod`, the session backs up `prod`'s database, never
  deletes the backup, and names its path only to the owner. Before its
  first change to a settings section, a host's count, or a pool's limits,
  it records the current value, and at close-out it restores each one
  unless the proof's contract says to keep the new value, and reports any
  value it couldn't restore. At close-out it also resumes a `prod` it
  paused, leaves the daemon running, and reports any pause or stop it
  leaves in force. The owner's harness
  permission rules enforce the delegation: the repository stores no grant,
  and the daemon checks none. In a delegated run this replaces revision
  125's rule that only the operator runs `execution pause` and `resume`,
  and Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)'s
  rule that the operator records each pool's limits.
  The grant's wording, the command lines, and the record live in the
  exit-run skill (`.claude/skills/exit-run/`). Revisit once Stage 1 of
  tracker #3201 lands and `prod` carries real work.
- **An update is provisional until the new build reopens** (revision 116; not
  built yet, tracker #3113). A new build is checked against a copy of the
  database before the drain, so a build that can't read the data is refused
  while the old one still runs. If the updated daemon fails to start, the
  previous bundle and database come back and the update's drain ends. This is
  not a downgrade path: it
  undoes only an update that never reopened, and nothing is restored once the
  new build has lifted the drain.

`dev` ships with the first installer change, alongside `prod`: the installer's
identity constants become parameters of the environment either way, so a
second tier costs a second plist and registration, not a second installer.

**End state.** The hardened dedicated-user mode (Section [5.2](#52-the-daemon-and-its-supervisor), deferred) is the
guarantee these rules approximate: a separate account owns the `prod` state
root, so no process running as the operator can reach it at all. Until it is
scheduled, the Phase 1 stand-in is the ephemeral guard: an `ephemeral` daemon
refuses to start when a database, state, or credentials path resolves under a
supervised tier's state root, except the two App directories a deputy run
names under Rules, or when it is asked to listen on a supervised tier's
port. Because a deputy run publishes through those two directories, the
dedicated-user mode must give it a path to the App's single authority that
does not open them as the operator, such as publishing through the
production account; the mode's own unit chooses the mechanism.
Every such guard runs in the process it constrains. The guards stop
accidental misuse, not a process that deliberately claims `prod`.
Production's own protection is the per-database lock, which refuses a
second daemon on the same `-db`, and exclusive locking, which refuses every
other SQLite connection to the live database while the daemon runs, apart
from a brief gap if the store reconnects; neither applies while `prod` is
stopped.

### GitHub App Agent Identity

Each Freeside operator is a distinct agent principal and holds their own GitHub
App registration or registrations. Registrations and private keys are never
shared across operators. A principal may map to more than one numeric App ID
under the work-account posture below. But every App ID is explicitly bound to
exactly one trusted principal.

Registration topology is owner policy, not an architectural distinction:

- **Default: one public App per operator.** The operator's personal account
  owns the registration. It is installed separately on the operator's personal
  account and on each repository-owning organization, through GitHub's native
  install or approval flow, with repository-scoped selection. This default is
  permitted only while the Section [5.5](#55-the-ci-trust-boundary) mint gate applies unconditionally;
  GitHub inputs can cause AttentionItems only through a trusted principal and a
  recorded installation-to-repository binding; there is no unauthenticated
  GitHub write path into the attention system; and the always-on
  installation-grant janitor below is active.
- **Opt-in: one private App per repository-owning account.** An operator may
  choose this work-account posture when an organization must own and terminate
  the credential. Each such registration still represents that operator and is
  never shared with another operator. The same mint, attention, and
  installation-grant reconciliation gates apply. Private visibility is not
  treated as a substitute for them.

Before it redirects to create or approve an installation, or to add a repository
to an existing selected-repository installation, `freesided onboard` records
exactly one single-use pending-install-or-expansion intent. The intent contains
its `active_epoch`, `durable_intent_revision`, registration, expected numeric
owner, installation ID when known, current trusted repository IDs, exact
expected post-change repository IDs, required `repository_selection: selected`,
callback nonce, and expiry. In portable mode, the redirect waits until the
intent and the state it references reach the remote durability frontier.

The intent grants no authority beyond existing trusted bindings. In particular,
the added repository cannot mint, publish, or reach attention. The janitor may
leave untouched exactly one remote installation that matches that owner,
installation ID when known, selected-repository mode, active epoch, durable
intent revision, and exact post-change repository set.

Expiry ends that exception, not the installation. After the intent expires, the
janitor still leaves untouched the one installation that matches its owner,
installation ID when known, selected-repository mode, active epoch, and durable
intent revision, until a replacement intent covers it or the operator removes
it. It checks that match from the installation record alone, whatever
repositories the installation holds, mints no token for it, and gives it no
coverage. On a trusted installation, an expired expansion's
post-change set is likewise not drift, and the installation keeps only its
trusted coverage.

A same-session callback that matches the nonce is an acceleration, not the
authority path. The active daemon also polls App-authenticated installation
state for exact pending matches. And `freesided onboard <repo> --resume` reopens
that state after another browser, session, or daemon restart. Either path moves
the intent only to ready-for-review.

Promotion still requires the canonical owner, installation, selected mode, and
post-change IDs, plus acceptance of the local one-time trust review. That
acceptance atomically creates the installation-to-repository binding. A missing,
ambiguous, over-broad, replayed, stale-epoch, superseded-revision, or expired
match fails closed and invalidates the intent. Ordinary reconciliation then
resumes, except that the janitor keeps an expired match's installation as
stated above.

Every registration, public or private, requires the always-on installation-grant
janitor. The daemon refuses to operate a registration without it. The janitor
enumerates every installation and its granted repositories. It checks them
against the recorded principal, owner, installation, and repository bindings.

Before it mints any installation token, it uses the App-authenticated
installation record to require either a trusted binding (and, for a public
registration, a trusted owner) or an unexpired pending envelope whose
registration, expected owner, installation ID when known, active epoch, and
durable intent revision match current state. This pre-token gate does not claim
that the pending repository set matches. It deletes and audit-logs every other
installation from that metadata alone, apart from the expired intent's
installation kept above. It does not enumerate that installation's
repositories.

For a candidate that passes this gate, the janitor first requires
`repository_selection` in the canonical installation response to be `selected`.
A missing or different mode is drift, even when the current repository IDs
happen to match. The janitor alone may mint an installation token without
`repository_ids`, so that complete repository enumeration is possible. That
token is narrowed to the minimum permission set that GitHub's list-repositories
endpoint accepts. This credential stays in daemon memory and may call only that
paginated read endpoint. It is never logged, persisted, or exposed to a worker,
and it is revoked as soon as enumeration completes or fails.

The returned repository pages are untrusted until pagination completes and their
canonical IDs form the compared set. Only then does a pending envelope become an
exact pending match, and it does so by matching its expected post-change
repository set. For that exact, unexpired match only, the expected owner and
post-change repository set are temporarily exempt from the untrusted-owner
branch and the unrecorded-grant branch. The exception grants no authority and
disappears on promotion or expiry; after expiry, only the keep stated above
remains.

Outside that exception, any unrecorded repository grant immediately suspends and
audit-logs the whole affected installation. That includes `all repositories`.
That suspension is terminal quarantine. Freeside records the observed grant set,
deletes the installation with App authentication, invalidates its binding, and
requires a fresh native installation through the pending-intent flow. It never
automatically unsuspends a drifted installation or mints a token against it.
Unsolicited installations and repository grants never authorize Freeside minting
and never reach the attention system.

A registration therefore has exactly one authority: every daemon that
publishes as it reads the same trusted bindings, pending envelope, and
janitor journal. The janitor deletes every installation its authority does
not name, so a daemon holding its own authority for a shared registration
deletes the other daemon's installations. It does so at startup, whether or
not the other daemon is running, so stopping one daemon does not help
(Rules under [Environments](#environments-prod-dev-and-ephemeral) above).

Every registration, in either posture, requests `issues: write` beside the
publication permissions, for the specification comment (Section
[5.11](#511-github-integration-reconciliation-plus-intake)) and later for follow-up filing (Section [5.17](#517-follow-up-issue-filing)). An
existing registration gains it only when its owner accepts the permission
change on GitHub (#1416). Until then the comment ends as a definite refusal and
nothing else changes.

Every registration also requests `workflows: write`, for publication under
an `advisory` trust profile (Section [5.5](#55-the-ci-trust-boundary)). An
existing registration gains it only when its owner accepts the permission
change on GitHub; until then every publication under `advisory` ends as a
definite refusal, whether or not it edits a workflow.

Registration uses the manifest flow, and the initial key lands directly in
protected storage. Each additional machine receives a distinct private key
within the registration. For each machine, Freeside computes and records a
SHA-256 public-key fingerprint. It is the same fingerprint GitHub displays in
the App settings. Freeside uses that fingerprint to identify the exact key the
operator must delete when a machine is lost, retired, or compromised. So a
single key can be revoked without replacing its siblings. Copying PEM files
between machines is outside the contract.

GitHub App names are globally unique and limited to 34 characters. GitHub user
and organization names can reach 39. Freeside generates a suggested name by
truncating the account-derived portion while keeping a legible username. It
reserves room for a numeric collision suffix and retries with increasing
suffixes. The requested name is only a suggestion. The manifest conversion
response supplies the canonical numeric App ID, name, and slug that Freeside
stores. After that, App names are effectively immutable policy, because a
rename churns the visible `[bot]` login. Trust decisions continue to use only
the numeric App ID.

Daemon-authored agent commits use the selected GitHub App bot as their Git
author and committer. The name is `<app-slug>[bot]` and the no-reply address is
`<bot-user-id>+<app-slug>[bot]@users.noreply.github.com`. This makes GitHub
associate the commit with the same visible App principal and avatar that
publishes it. Freeside resolves and records the bot account's numeric user ID
from the canonical App slug. Before execution or import, it requires the
durable per-run attribution to match the registration that the
repository-scoped installation token selected. The bot user ID and slug are
attribution metadata, not trust inputs. This human-readable provenance
complements credential-level attribution. It never substitutes for the App-ID,
installation, repository, or token-mint checks.

Defaults are hosted ntfy, embedded SQLite, one configuration directory, and
`attended_dev` with honest isolation-class reporting.

The Phase 1 reference deployment is fully unmanaged (Section [5.1](#51-overview)). It uses
Tailscale for remote reachability, ntfy for notification delivery, `freesided`
as workflow authority with local state and artifacts, and an
operator-controlled external probe for away-from-host monitoring. It runs
standalone: the operator-selected conforming replica backend arrives with
portable mode in Phase 2 (Section [11](#11-roadmap-build-order-and-coordination), revision 46). Future
managed implementations (relay, push, storage, monitoring) may substitute
convenience infrastructure without changing the authority model. The one scoped
exception is a managed replica backend. It carries Section [5.10](#510-coherent-backup-encrypted-checkpoints)'s head trust
(activation fencing and recovery frontier). Every managed implementation is
deferred, none is scheduled in Phase 1, and the unmanaged deployment stays
supported permanently.

Phase 1A exit targets, verified on a clean VM or spare machine (that
clean-machine proof was owner-deferred to #428 at the 1A exit, recorded on #231
on 2026-08-01):

- fresh machine to first run in under one hour; and
- repository onboarding in under thirty minutes with exactly one Freeside
  manual review, when the selected App installation and any organization
  approval are already complete. GitHub's native installation or approval is an
  account-onboarding prerequisite that is measured separately. After it
  completes, `freesided onboard` resumes the same onboarding transaction.

The owner removed the clean-machine proof (#428) and its machine-and-credential
prerequisite (#1621) from wave 8 on 2026-10-07. Both remain open and
unscheduled. Their future placement, including whether they are required for
the 1B.1 exit, is undecided. These timing targets remain the acceptance targets
for #428; no clean-machine result is claimed.

## 11. Roadmap, Build Order, and Coordination

### The First Repository Is Deliberately Boring

The first managed repository is **not Freeside**. Freeside often changes
control-plane paths, so it is the hardest possible starting case. It follows
gh-imgup on the trigger below. The selected first target is
`freeasinbird/gh-imgup`, a small TypeScript CLI. Language and toolchain are not
selection criteria. The generic recipe and project-image model must verify the
repository honestly.

The selected repository must:

- have automation authority that the current machine-readable `WorkflowAudit`
  and `AutomationTrustProfile` can represent without repository-specific logic;
- support deterministic, networkless clean verification through a trusted
  recipe, with its toolchain and dependency closure baked into the project
  image;
- contain representative ordinary changes that can pass through the gauntlet
  without needing to touch publish-blocking control-plane paths;
- have enough genuine work for the several real items the 1A.2 exit requires;
  and
- allow installing the Freeside GitHub App and a one-time human review of the
  generated trust profile.

Prefer, but don't require: a small code and dependency surface, fast direct
verification commands, low PR-reachable automation authority, no UI evidence
requirement, and infrequent workflow or instruction-file changes. Ordinary
repository features such as tag-only release automation belong in the audited,
digest-bound trust profile. They are not prose exceptions.

**Freeside follows gh-imgup and manages its whole repository (revisions 92,
113, 118, and 120).** After the first completed unattended run on gh-imgup (the wave 8
exit proof), Freeside is onboarded as a managed repository for every path,
`app/` and `images/` included, so no task needs a judgment of its edit set
before Freeside takes it; writer work that itself needs macOS keeps the
bootstrap exception (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)). A task may edit the agent-base and exporter
definitions in `images/`. The daemon builds, probes, and admits the Claude
base from the merged tip through agent-base upkeep (#2338), the operator
builds the other images, and no task builds or adopts the image it runs in
(Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)). Onboarding
waits until the project image, carrying the Go and Swift toolchain paths,
verifies the Linux-clean checks and the macOS verification executor verifies
the Apple-only ones, both networkless under the criteria above (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Toolchains and
macOS Execution). A cordoned candidate's checks run as cordoned checks on a
host instead (Cordoned Verification; revisions 137 and 150). How Freeside's own
project moves to cordoned mode once its cordoned launches pass conformance, and
what happens to its `history` recipe commands, stays with #4003 and the units
revision 150 calls for (revision 150).
Freeside's trust profile protects no repository-specific path and marks
automation-control advisory (owner, 2026-11-11; Freeside's profile takes
`advisory` at its next onboarding review), so agents may edit verification recipes such as `scripts/check.sh`,
the materiality rules in this plan, and CI workflows. The owner accepts what
follows: a candidate that edits a check script is graded by its own edit,
and the plan's materiality gate rests on the owner's review of the pull
request. The work runs on the ad hoc tracker #2873, starts by fiat, and does not gate the
1B.1 exit.

**macOS execution: Linux-first cores and a credential-free verifier (revision
96).** The class revision 92 left open is decided in Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), macOS Execution:
a Swift project's agents develop in Linux wards against a Swift project image;
a credential-free macOS verification executor, the which revision 137 keeps on
the daemon's host, verifies the Apple-only modules under `unattended` as
pooled per-slot accounts; and writer work that needs macOS waits for a
UI-writer tier (a VM since revision 137) that Phase 4 keeps. The executor
holds neither a token nor a placeholder, so it sits outside the credential
modes. A UI writer in a VM guest holds a provider token as a file under
`subscription_contained`, as a ward does; a host-run writer context, on either
Mac, waits for `subscription_injected` (Section
[5.4](#54-credential-modes-egress-profiles-and-concurrency)), where it holds a
placeholder, which is what makes it defensible at all (revision 95). That mode
is held (revision 103), so these writers keep waiting and never fall back to
copying the token. Two spikes on the reference host gated the text: SwiftUI
`ImageRenderer` renders for a uid with no window-server session, and per-uid
packet-filter rules refute off-host egress while a sandbox profile closes
loopback and the system resolver. Freeside's module split is done (#2182), so
the Linux-clean half of `app/` can build and test in a ward once the Swift
toolchain path lands. The order of work, on tracker #2873 (revision 113): the
Swift toolchain path for project images (#2183); one image that carries both
Go and Swift (#2881); trusted recipe commands that name their room (#2875);
the executor (#2876, #2877, #2878, #2879, #2880); verification across both
rooms (#2882); the whole-repository onboarding (#2883); and the live run
(#2382). Straylight still needs its module split, in its own repository,
before it can follow the same order. `app/` is onboarded once the executor is
conformance-proven; writer work that itself needs macOS stays under the
bootstrap exception.

Revision 134 ends that wait: a cordoned writer on the daemon's host serves
writer work that needs macOS, holding its token under
`subscription_contained`, and the hold on `subscription_injected` stays
(Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
Cordoned Runs; tracker #3462). Revision 135 moves a cordoned candidate's
Apple-only checks from the executor's slots to cordoned verification on the
daemon's host; the executor keeps every other candidate (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned
Verification; tracker #3619).

Revision 137 runs cordoned writers and their checks on extra hosts as well as
the daemon's, as each host's run account, and replaces revision 135's
cordoned verifier with a self-check on a host, which proves no clean room;
the project's CI and the owner's review are the independent check, and the
executor still keeps every candidate the self-check doesn't take (Section
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned Runs,
Cordoned Verification, and Execution Hosts; tracker #3619).

Revision 150 replaces the role split with two per-project execution modes:
cordoned mode (the default), where every agent role (specifier, researcher,
implementer, remediator, reviewer, and shadow reviewer) runs under the cordon,
every recipe command runs as a cordoned check on a host unless the operator's
explicit setting sends a task's macOS-host commands to the slot executor, and
no ward starts for any role or check;
and ward mode, where every role runs in a ward and candidates are verified in
a clean room. The newly cordoned roles stayed on the daemon's host in that
revision, with fleet placement of every role left to revision 155 (below),
and each harness
runs cordoned only on a passing conformance record covering that cordoned
launch (Sections [5.4](#54-credential-modes-egress-profiles-and-concurrency)
and [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes); tracker
#3462).

Revision 155 places every role: the specifier, researcher, reviewer, and
shadow reviewer go to any eligible host as writers and checks do, a judgment
call may run on any eligible host with the daemon's host as its fallback, and
no placement rule names a provider. Each harness still runs cordoned only on
its conformance record, and Antigravity stays in a ward on the daemon's host
until #4394 reports and a cordoned launch passes conformance. Import,
publication, credential probes, every forge credential, and every durable
record stay the daemon's; the one credential check on a host is of the
Antigravity sign-in that host holds. None of it is built
yet; its units follow the ones that cordon these roles on the daemon's host
(Sections [5.4](#54-credential-modes-egress-profiles-and-concurrency),
[5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), and
[5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)).

### Phase 1A: The Secure Publish Path, in Three Internal Exits

Phase 1A proves the secure path from controlled input to published PR.

#### Open-Source Publication, Accelerated

The entire monorepo, including owned prior revisions, is licensed under
AGPL-3.0-or-later and will become public after the licensing change lands,
except the top-level `skills/` directory, which is licensed under CC BY-SA
4.0 (External-Harness Submission, below; revision 154). This
moves only the packaging and visibility decision forward from Phase 4, so the
project can use public-repository CI capacity. It doesn't advance Phase 4
features or create new support commitments. See
[`docs/decisions/0001-license-freeside-under-agpl.md`](decisions/0001-license-freeside-under-agpl.md).

#### 1A.0: Control Plane with Fakes

Flow:

`fake run → AttentionItem → iPhone decision → second-device convergence →
conversation feedback → fake invocation → workflow transition`

Exit requires:

- All seventeen sync and device tests;
- Idempotent command retry;
- Kill-before and kill-after recovery with fakes; and
- No dependency on containers, Claude, publication, or backup complexity.

#### 1A.1: Secure Publication with a Fake Candidate

Flow:

`fake candidate → workspace handoff → gauntlet → clean verification → daemon
GitHub publication → ready item`

Exit requires:

- Containment of malicious fixtures;
- Blocking candidate automation-control paths and surfacing
  reviewer-instruction edits as advisories;
- Verification bound to the exact recipe and head;
- Effectively-once PR creation;
- Successful checkpoint restore, with local-only acceptable; and
- Completion in `attended_dev`; unattended operation is not required.

#### 1A.2: Real Unattended Execution

Flow:

`Claude → proven credential mode → proven ward handoff → gauntlet → clean
verifier → audited publication → iPhone`

`freesided submit` creates or fetches the task and starts its specification run
under manually configured unattended preconditions.

Exit requires:

- Green runner conformance, including the workspace-handoff gate;
- No undeclared credential in any workspace;
- The reusable project-image builder proven by hand against the selected
  repository at an exact commit and recipe, with its digest-pinned result
  available to an admitted run;
- Several real tasks completed without terminal intervention; and
- `setup`, `onboard`, and `doctor` packaging the proven manual operations,
  including that same project-image builder, and meeting the Section [10](#10-operations-and-onboarding)
  targets (the clean-machine proof of those targets was owner-deferred to #428
  at the 1A exit; its future placement is undecided, as recorded in Section
  [10](#10-operations-and-onboarding)).

#### Phase 1A Build Order

1. Domain, synchronization, devices, and fakes.
2. Clients and the seventeen permanent tests.
3. Export, gauntlet, and verifier with fake candidates; artifact store with
   checkpoint and provenance rules.
4. Publication, reconciliation, and kill tests.
5. ward and its handoff gate, then the Claude agent base.
6. The reusable project-image builder (#334), manually proven against the
   selected repository.
7. The Claude driver and real tasks (#237), consuming that project image.
8. `setup`, `onboard`, and `doctor` (#238), packaging the same builder.
9. Phase exit.

Investigate the workspace-handoff gate early and in parallel because it is the
largest runtime unknown. It blocks only 1A.2, never 1A.0 or 1A.1.

### Phase 1B: The Useful Workflow, in Three Internal Exits

Phase 1B turns the secure path into the useful daily workflow:

`labeled issue → research (the researcher's report and daemon-fetched
sources) → specification → spec approval →
implementation → gauntlet → Freeside-invoked review (Section [7](#7-review-policy),
pre-publication) → finding adjudication → yield-driven remediation and
pattern sweeps → diminishing-returns or dispute item → clean: PR under a
trust profile, carrying the Section [7](#7-review-policy) review outcome and its declined and deferred findings → checks →
ready-for-final-review with yield history → human GitHub merge`

External review activity on the published PR re-enters the workflow
asynchronously when it arrives (wave 8; #524, sharing the
re-entry-after-terminal-state trigger shape with #502). It is not a stage of the
chain and never a readiness prerequisite.

Phase 1B adds:

- the specifier and research fetcher;
- the researcher, which does the specifier's web search (revision 76; the
  contract #1656, the ward's research launch #1657, and the specification
  loop #1658, filed as deferrals with no wave yet);
- label-initiator intake (scan-query initiators stay Phase 2);
- the Freeside-invoked review stage (Section [7](#7-review-policy); implementation #427;
  pre-publication re-anchor #527), with ReviewSource freshness verification
  and automatic re-review testing;
- finding classification with sampled accuracy and second adjudication;
- finding adjudication between classification and remediation (Section [7](#7-review-policy);
  #697);
- convergence policy and the shadow arm;
- provenance-gated EvidencePublisher;
- `max_parallel_executions` per usage pool, visible to scheduling
  (revision 72);
- two Claude subscriptions as the execution capacity, routed by an
  operator-set policy (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), routing policy; revision 99): the
  usage observation per pool and window, the router above admission, the
  routing policy as an in-app operator setting, and the account usage view
  on Mac and iPhone. The Codex execution driver, the hedge against
  single-provider stalls (Section [14](#14-risks)), moves to Phase 2 with the
  `agent-codex` agent base, the project images the reusable builder derives
  from it (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)), ward's second vendor topology, and the Codex
  adapter registration, still behind the admitted-agent contract (Section
  [5.4](#54-credential-modes-egress-profiles-and-concurrency)) and the #401 pre-adoption gates, closed 2026-08-02. Selection
  is a lineup line, a task line, or a routing policy's recorded choice
  (revisions 73 and 99), never silent; and
- the task timeline screen, with each run's timeline beneath it.

Precondition: the verified 1A exit. 1B proceeds in three internal exits.

#### 1B.0: The Useful Loop

This exit covers the workload above, with the review step rebased onto the
Freeside-invoked binding. It also covers the Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) judgment-call
contracts, with the finding classifier as the first ceiling-bounded annotation
site and the diagnostic as the first advisory-only site. It covers the Section [6](#6-verification)
verification state algebra and the Section [5.16](#516-the-durable-scheduler) scheduler with the four
consumer-backed timer kinds. It covers the tasks list (project-filterable,
showing attached watches and deadlines) with the task timeline and each run's
timeline beneath it, and
Section [5.18](#518-the-world-model-post-merge-recompute-and-frontier-projection) capture hooks recording from the start.

Contract sequencing inside 1B.0: the scheduler and the Section [7](#7-review-policy) review-stage
chain (#427 and its substrate) gate first real-backlog use (revision 26,
amending revision 25's scheduler-only statement). The state algebra and the
effect-registry retrofit of `task_proposal` land within 1B.0 behind them,
serialized per contract discipline but off the loop's critical path.
Real-backlog use begins during 1B.0 as soon as the minimal loop stands, at the
close of wave 4 (this section's coordination table).

#### 1B.1: Decision, Operational, and Provider Closure

1B.1 spans waves 7 through 9 of this section's coordination table, the way 1B.0
spanned waves 3 through 6 (wave 10 folded into wave 9, revision 99). Each wave
proves one outcome and ends with its own audit. The internal exit is evaluated
once all three have closed.

- **The decision surface closes (wave 7).** This wave delivers the revision-40
  attention-presentation contracts, their daemon fact producers, and client
  adoption: every Phase 1 card action executes on Mac and iPhone, every card is
  self-contained at its Section [9](#9-comprehension) altitude, and facts stay distinct from claims.
- **Operation closes (wave 8).** This wave delivers human-gated follow-up issue
  filing (Section [5.17](#517-follow-up-issue-filing)), which consumes the follow-up recommendations that
  adjudicated deferred dispositions record (Section [7](#7-review-policy)). It also delivers the
  doctor credential-integrity probe (Section [10](#10-operations-and-onboarding)), the stall heartbeat (Section
  [5.12](#512-workflow-definition-initiators-and-artifacts)), the external daemon-liveness probe (Section [5.2](#52-the-daemon-and-its-supervisor)), held-work and
  stopped-operation signals, the registry egress profile and the policy-gated
  image rebuild, and re-entry of published-PR activity.
- **Claude capacity closes (wave 9).** This wave delivers one agent
  vocabulary across execution, review, and daemon judgment (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)),
  and routing between two Claude subscriptions by an operator-set policy, with
  usage observations per pool and window, their collection and refresh, and
  the account usage view on Mac and iPhone (Sections [5.4](#54-credential-modes-egress-profiles-and-concurrency), [8](#8-observability-and-optimization-telemetry), and
  [10](#10-operations-and-onboarding)), so the operator sees how full each subscription is and the
  policy sends new tasks to one subscription until its window is exhausted
  (revision 103). The Codex execution driver and pi moved to
  Phase 2 (revision 99).

#### 1B.2: The Initiative View

The Section [5.18](#518-the-world-model-post-merge-recompute-and-frontier-projection) frontier projection and deterministic initiative view ship as
one minimal deterministic projection (owner decision), under Section [5.18](#518-the-world-model-post-merge-recompute-and-frontier-projection)'s
rendering and coverage discipline. This placement materially overturns two
statements recorded in Section [13](#13-decisions-log): Section [4](#4-the-attention-model)'s GitHub Projects as the all-work
view, and this section's former Phase 3 placement for the initiative view.
1B.2 also delivers project-image upkeep (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)), so unattended
operation keeps working as dependencies and the daemon change. This extends
1B's scope by owner decision (revision 98).

Clients edit one class of setting directly: an operator setting, which
chooses within what the committed tree allows and approves
nothing (the routing policy and task lines, Section [5.4](#54-credential-modes-egress-profiles-and-concurrency); revision 99).
Every other configuration change passes Section [5.8](#58-control-plane-trust)'s control-plane gate
through an operator-authored PR; for recurring preferences, the Section
[4](#4-the-attention-model) policy-proposal path; or, for image policy (Section [5.8](#58-control-plane-trust)), the
operator's own edit of their host configuration or, for one repository, an
approved image-policy adoption card (revision 101). When deferred settings surfaces ship for
those, a configuration-change proposal kind joins the Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)
registry with those surfaces as its consumer. Approval cards, never edit
forms, stay the client surface for them.

The following are deferred past 1B, with provisional contracts where Section
[5.19](#519-deferred-subsystems-provisional-contracts) records one:

- The planner judgment call.
- Scoped consent grants.
- External findings ingestion.
- The pre-publication adversarial pass.
- The readiness registry.
- The project detail screen.
- Past-work history.
- The system/schedules page.
- Consent-grant UI.
- Plain-English scheduling (CLI-first and sequenced before any conversational
  surface; owner decision).

Open question carried: daemon construction of meaningful multi-commit history
without guessing intent (current fallback: a single clean re-authored commit).

Exit requires:

- No patrol of agent windows;
- No manual polling;
- Productive review rounds that run without prompting;
- Consolidated low-value interruptions;
- Approvals decidable from the phone;
- Useful, correct work per unit of attention materially above baseline;
- A low exceptional-interruption rate; and
- False-ready performance within Section [12](#12-exit-criteria-definitions).

Approvals decidable from the phone covers every Phase 1 card action except
turning a recurring diminishing-returns preference into a project-policy
proposal (`convert_to_policy`). That action waits for its deferred control-plane
proposal surface (Section [4](#4-the-attention-model)). Until that surface lands, the client omits it from
its action surface and never renders it disabled (revision 40). A routed
`review_dispute` likewise renders no adjudication action until its transaction
lands (#1016; Section [4](#4-the-attention-model)). That unit binds to a trigger, not a wave row: the
first routed `review_dispute` that parks a run on the real backlog. That trigger
signals that the transaction is now worth its chain link; it authorizes nothing
by itself. On it the planner schedules #1016 into the open wave, or into the
next wave at planning when none is open (revision 46). If none fires in 1B,
the exit records this carve-out and #1016 drains with Phase 2.

### One Daemon for Every Project, in Three Stages

Revision 125 commits Freeside to one supervised daemon that runs real work
for every onboarded project, and returns the deputy to an attended run of an
unreleased build (Section [10](#10-operations-and-onboarding), Environments).
Three stages deliver it. The work runs on the ad hoc tracker #3201, which
lists its units, and the units start by fiat. The tracker's interim rule
is that hand-run sessions stay the working path, and the deputy keeps
working, until it closes.

- **Stage 1: `prod` executes, one project enabled.** The installed `prod`
  reads its settings from the store and runs real work for one project
  under launchd. It hands the App authority to a deputy run only through an
  execution pause (Section [5.2](#52-the-daemon-and-its-supervisor)), and
  every container it starts on its own reserves memory (Section
  [5.4](#54-credential-modes-egress-profiles-and-concurrency), Machine
  Capacity). Exit: live runs show a real Freeside issue
  going from submission to a ready pull request on the installed daemon,
  the daemon recovering the run after `kill -9` and, on that recovered
  install, a card approved from the phone with no new pairing; and a
  deputy run completing after `execution pause` and `prod` executing again
  after `execution resume`. Automated tests show that neither process
  opens the App authority beside the other. Image upkeep and a scheduled
  proof pass waiting for memory on a full budget are shown by a live run
  until automated tests show both waits as the daemon composes them (revision
  140).
- **Stage 2: many projects, and the process-wide waits removed.** Every
  gate and loop resolves per project, and a task waits only for the five
  resource limits or its own project's state. Exit: a live run shows tasks
  from two projects on different images in flight at once in one daemon,
  and the only waits it observes are the five resource limits (Section
  [5.4](#54-credential-modes-egress-profiles-and-concurrency)), a project's
  own state, and bounds kept on purpose, such as oldest-first memory order.
  The two projects' verifications overlapping, and breaking one project's
  readiness holding only that project, are each shown by a live run
  until an automated test shows it. Automated tests show that with one
  project's GitHub, research, and provider calls stalled, the other still
  dispatches, verifies, and publishes; a running daemon has no way to
  stall one project's calls (revision 149).
- **Stage 3: operate and measure.** Measure the installed daemon's pace with
  the resource limits raised to what the host carries, and close or
  re-scope the open issues the change affects. Exit: a week's measured pace
  on the installed daemon is recorded, with the binding constraint named.

### Timeline Strips, Work Status, and Cause Counts

Revision 126 commits Freeside to three ways to see where a task's time goes
and which causes repeat. One of them, the work status view, comes forward
from Phase 3. The work runs on the ad hoc tracker #3231, which is not a
wave tracker; it lists the units and the exit checks, and its units start
by fiat.

- **Timeline strips.** A strip on the run timeline and the task page shows
  to scale how long the agent worked, how long the run was held and why,
  and how long it waited on a decision.
- **The work status view.** Section
  [8](#8-observability-and-optimization-telemetry) states what it shows.
- **Cause counts.** A command counts which causes repeated in a period,
  with no model run.

All three read stored records and decide nothing. The initiative view
stays in [1B.2](#1b2-the-initiative-view).

### External-Harness Submission

Revision 154 commits Freeside to letting an agent in an external harness,
such as Claude Code, Codex, or Antigravity, submit tasks to `prod` from any
machine the owner pairs, without an SSH key or a full device credential.
The work runs on the ad hoc tracker #4499, which is not a wave tracker; it
lists the units and the exit checks, and its units start by fiat.

- **A `submit_only` device.** Signet gains the device scope in Section
  [5.14](#514-client-synchronization-and-conversations) (Devices, Commands,
  and Caches): a credential that reads the revision and submits tasks, and
  nothing else. #4496 built it.
- **Opt-in duplicate refusal.** A submission may ask to be refused when an
  unfinished task in the project already holds its source (Section
  [5.12](#512-workflow-definition-initiators-and-artifacts)). #4497 builds
  it.
- **A submission skill.** #4498 adds a skill, with its own small client,
  that people install into an external harness and that submits issues to
  `prod` and exits. It starts after #4496 and #4497 merge.
- **The `skills/` directory.** Skills that people install into external
  harnesses live in the top-level `skills/` directory and are installed
  with `npx skills add` or `scripts/link-skills.sh`, which #4498 adds.
  `.claude/skills/` and `.agents/skills/` keep the skills used to develop
  Freeside, which stay with the code they serve. `skills/`, including any
  script a skill bundles, is licensed under CC BY-SA 4.0, an exception to
  the AGPL grant (Open-Source Publication, Accelerated, above;
  [ADR 0001](decisions/0001-license-freeside-under-agpl.md)): a skill that
  people copy into their own harness is a knowledge artifact under
  [`LICENSING-PHILOSOPHY.md`](../LICENSING-PHILOSOPHY.md), and one license
  for the whole directory travels with each copy.

### Implementation Coordination (Building Freeside with Agents)

Contracts and fakes coordinate implementation. The required check on the
landing tip keeps parallel work honest.

| Wave | Shape | Work |
| --- | --- | --- |
| **0: foundations** | Serial | Module, dual-platform CI, domain package, schema and migrations, outbox, interfaces, fakes, and provisional API schema. Domain and migration PRs are exclusive. Shared-interface work is `kind:contract`. |
| **1: subsystems** | Parallel lanes | signet, gauntlet, publish, ward, and the saddle pair. |
| **2: convergence** | Integrated | Workflow engine, real driver, end-to-end fakes, and real work. The **spine** owns integration and contract adjudication. |
| **3 (1B.0): loop foundations** | Parallel lanes | Spine, serialized: the Section [5.16](#516-the-durable-scheduler) scheduler (four timer kinds, trusted-job ticker migration), then Section [5.18](#518-the-world-model-post-merge-recompute-and-frontier-projection) capture-hook recording. Ward: #401 gates 1/2/4/5 as parallel probes, then the #404 base image pinned per gate 2's outcome. App: Mac-first operator access (Section [10](#10-operations-and-onboarding)). |
| **4 (1B.0): the review stage** | Serial | The spine rescopes #406/#407 into review cores and execution remainders, then lands the review-selection contract core, the review ward-topology slice, #405 only if review needs a project-derived image, and #427 (landed PR-anchored under the then-open Section [7](#7-review-policy) fork, resolved pre-publication in revision 28; the implementation re-anchor #527 landed in PR #530). Its close stands the minimal loop; real-backlog use begins. |
| **5 (1B.0): loop depth** | Parallel lanes | Specifier and daemon research fetching with the spec-approval gate; label-initiator intake; the Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry) classifier and diagnostic sites; the provenance-gated EvidencePublisher (first slice: the Section [7](#7-review-policy) disposition history at publication, #525); the runs list and run timeline; the `max_parallel_executions` experiment. The contract track drains the Section [6](#6-verification) state algebra, then the effect-registry retrofit of `run_proposal`. The supervision core consumes the revision-27 Section [5.2](#52-the-daemon-and-its-supervisor) contract, pulled forward by owner fiat: #454's daemon side and the app-side LaunchAgent and menu-bar unit. |
| **6 (1B.0): convergence and yield** | Integrated | Convergence policy and the Section [7](#7-review-policy) finding-adjudication routing (#697; the spine assigns its contract splits at wave planning); the Claude shadow arm with second adjudication and sampled classification accuracy; automatic re-review of remediation heads as a standing integration test; yield history on ready-for-final-review; the full chain on the real backlog. iOS on-device install (Section [10](#10-operations-and-onboarding)). 1B.0 exit. |
| **7 (1B.1): the decision surface** | Parallel lanes | The decision surface closes and reads from the phone. Contract-first, positions assessed by the spine at planning (unassessed pairs serialize): the revision-40 attention-presentation cluster (the Section [4](#4-the-attention-model) recommendation shape and Section [9](#9-comprehension) typed minimum card facts, #917, which must retire `adjudicate` or reassign it to an executable `review_dispute` transaction before client adoption; decision-surface identity, #942; per-type card facts, #724; adjudication finding context, #892; per-invocation cost observations, #901), then transaction closure for the remaining Phase 1 pending actions (#918, #919, #920, #921) and the retirement of `choose_alternate_profile` (#936), then Section [5.15](#515-evidence-and-images) evidence metadata (#922), pairing identity facts (#923), readiness rendering (#982), and the Section [8](#8-observability-and-optimization-telemetry)/9 comprehension-telemetry contracts the wave-11 exit evaluation reads (#924, the first unit to slip to wave 8 if review bandwidth binds). Beside the chain: the daemon fact producers, client adoption (the provisional Swift `ActionOutcome` and mock server converge with the daemon's `discuss` and spec-approval `request_changes`), and the Section [9](#9-comprehension) summary layer (#723, stage-agent-sourced, no daemon-inference call). The adjudication-size contract (#961) is placed here or in wave 9 at planning. Deferral drain: the attention-presentation and card-fact clusters only. Exit proof: every rendered Phase 1 action executes on Mac and iPhone; no action stays pending, disabled, or decorative; every card is self-contained at its Section [9](#9-comprehension) altitude; facts stay distinct from claims. |
| **8 (1B.1): operational closure** | Parallel lanes | Freeside runs unattended, says when it is stuck, and lets published-PR activity back in. The `effect_proposal` card, arriving with the source-issue closure proposal (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)) and reused by human-gated follow-up filing (Section [5.17](#517-follow-up-issue-filing)); the doctor credential-integrity probe (Section [10](#10-operations-and-onboarding)); the stall heartbeat (Section [5.12](#512-workflow-definition-initiators-and-artifacts)); the external daemon-liveness probe (Section [5.2](#52-the-daemon-and-its-supervisor), #510); the held-work item (#766); the review drift audit (Section [7](#7-review-policy); the #1048 contract, then #1049–#1053, floor before model site); the standing stopped-operation indicator (#980); device listing and revocation (#981); and the egress floor's first capabilities above it (Sections [5.4](#54-credential-modes-egress-profiles-and-concurrency), [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)): (a) the `provider_registry` profile, its policy field, and ward allowlist conformance, `kind:contract` because `EgressProfile` is a domain enum carried in the admission record, then (b) the policy-gated project-image rebuild in the reusable builder, `starts-after` (a) because its gate reads the registry set (a) declares; both build on merged #302 and #334. Ward container limits (#1597, revision 72) launch every ward container with a declared CPU cap and memory limit and measure real peak memory, so wave 9's memory budget reserves against recorded sizes; it has no open prerequisite and is startable at wave start. Re-entry after a ready-item invalidation (#502; the spine splits its contract half at planning) and external review ingestion on published PRs (#524) share the re-entry trigger shape and land together. Deferral drain: the operational and re-entry clusters, plus #1597. External first-round adjudication fallbacks wait for per-finding human decisions (#1989), using #1016’s executable dispute contract. Exit proof: an unattended real run completes; daemon death, crash loops, stalls, held work, a stopped state, a review loop that grows past its specification, and external review each alert without terminal patrol or manual polling. |
| **9 (1B.1): Claude capacity** | Parallel; split-eligible | Freeside runs on two Claude subscriptions, routed by policy. First, the Claude quantitative usage spike, filed at planning on the #1713 harness: whether the pinned CLI, or a read under the setup token outside it, reports a used share per window, model-scoped windows included, with no token refresh and no auth-store write. Its result fixes what the account usage view shows, per window: a share, or status and reset only, or unsupported. The contract chain, positions assigned by the planner: the usage observation record per pool (#1715, extended with the exhausted mark per window and the model-to-window map); the routing policy record and the router at a task's first admission, filed at planning (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), routing policy); revision 107's routing contract, the drain-first account and the tier and resets a selection cites, before the router (#2516); per-pool execution limits (#1596, `starts-after` the merged #1585); the host memory budget and machine-capacity hold (#1598; its prerequisites #898 and #1597 merged); the client contract for usage, refresh, reassignment, line changes, and the routing setting (#1719, with the sync-visibility question #1145 resolved before #1720 adopts its freshness contract); agent and run facts in the clients (#979); and the alternate-agent retry card (#869), the operator's move for a parked task (revision 103). Beside the chain: the Claude collector on the spike-proven path (#1717), collection, refresh, and reassignment (#1716), and usage state into sync (#1720); the account usage view on Mac and iPhone (#1721), usage facts beside the agent choices (#1722), the New Task agent picker (#1602, `starts-after` #979), the routing settings surface in the app, filed at planning, and the hold wording (#1599, `starts-after` #1596 and #1598); and the task-line change command (#1601) and the budget command (#1595, `starts-after` #1598). Specifier triage joins the wave by revision 106: the escalated-line contract (#2510), then the triage call (#2511, `starts-after` #2510, the router #2393, and the alternate-agent card #869); the exit proof does not cover it. Merged before the wave: the agent-vocabulary chain (#898, #899, #900, #1421), the shared-identity writer lease (#1585), the task-line record (#1600), and the enrollment cutover (#867). Moved to Phase 2 by revision 99: the Codex execution tail (#406, #407, #408, #873, #868, #1718) and pi (#895, #897). The planner splits this wave into 9a (records and routing) and 9b (views) at planning if the measured chain length exceeds review bandwidth; a realized split makes those halves numbered waves through a plan revision, because a wave tracker is titled `Wave N: <Name>`. Deferral drain: the agent, capacity, and subscription-usage clusters. Exit proof, which consumes no real allowance: an unattended run on a managed repository's issue (gh-imgup until Freeside is onboarded) completes with the writer's subscription chosen by the routing policy and the selection recorded with its policy revision; a fixture pass that seeds one subscription's model-scoped window as exhausted routes the next task's first admission to the other subscription, with the switch visible on the task timeline and cards, and every role of that task stays there; a fixture pass that seeds both pools' weekly resets routes a new task to the pool that resets sooner, and a named drain-first account takes it instead; a quota refusal injected mid-task parks the task on its subscription with no card and resumes it at the seeded reset; the operator moves a parked task with the alternate-agent card, and the move is recorded on the timeline; on Mac and iPhone the operator reads both pools' windows, reset times, and freshness, changes the routing setting from the app, and reads the recorded change; a seeded quota failure with no known reset raises the retry card with the latest readings beside it; and cost and independence records are correct (#901). 1B.1 exit evaluation. |
| **10 (1B.1): subscription operations** | Folded | Folded into row 9 by revision 99. No wave 10 tracker is created; rows 11 and 12 keep their numbers. |
| **11 (1B.2): the initiative view** | Integrated | Many work units become one picture. Typed relationship kinds in the Section [5.18](#518-the-world-model-post-merge-recompute-and-frontier-projection) capture records (#884, its position assigned by the planner), the frontier projection, and the deterministic initiative view rendering the dependency graph (#885). |
| **12 (1B.2): image upkeep** | Parallel | Freeside keeps each project's image in service with no operator step (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), project-image upkeep). Contract-first, its position assigned by the planner: the admitted-image pointer per agent base, the `image_upkeep` schedule kind, the upkeep refusal record and hold facts, and daemon-origin submission (#2332). Then, each `starts-after` #2332: the upkeep job (#2333, also `starts-after` #1792); default-branch tip observation independent of bound PRs (#2334); and the daemon-submitted maintenance task for repairs (#2336, also `starts-after` #1792). Then the Go module-source gate (#2337, `starts-after` #2333). The adoption record and the card's storage (#2379, a contract unit, `starts-after` #2378, the revision 101 unit) precede the adoption card for policy-clause refusals (#2335, `starts-after` #2333 and #2379). Agent-base upkeep (#2338) was deferred out of the wave. Exit proof: a dependency change merged outside Freeside within policy and a daemon upgrade each end in a new admitted image with no operator action; a recipe change ends in one approved adoption card and a new admitted image built at the tip under the adopted recipe; a recipe failing at the tip ends in a maintenance task's PR. 1B exit evaluation against recorded comprehension and operational evidence. |

Wave 5's row stays as built: it shipped the specifier with daemon fetching
only. The researcher (revision 76, #1656 to #1658) is Phase 1B work that no
wave row names yet, so it waits in the deferral queue for a planning sweep or
owner fiat.

Wave 7's transaction closure also retires the `publish_blocked`
`choose_alternate_profile` action (#936, revision 44). The publication path a
repository uses is repository configuration, settled at onboarding, never a
per-item choice. So the card keeps rerun, inspect, and stop. Publishing through
a fork when the repository is not pushable is a plain publication feature,
deferred to #1042. The phone-decidability exit holds once no rendered action
stays pending.

The deferral drain is bounded per row. Waves 7 through 9 each drain the clusters
named in their row and nothing else. A deferral outside them stays in the queue.
The long tail, including the `kind:fix` items on production paths that no 1B
exit proof depends on, does not drain in 1B. It binds to Phase 2's hardening or
to the issue's own trigger, and a wave sweep re-examines it only when a
scheduled unit trips its recorded boundary condition.

Parallel work follows three rules (#2020; `AGENTS.md`, Coordination). A unit
starts when it is authorized, nobody holds its claim, and every unit it lists
as `starts-after` has merged. A PR merges only after the required checks pass
on its content combined with the tip it lands on. A unit that must be written
against another unit's result lists it as `starts-after`; everything else,
including a conflict in text, is resolved at landing, and after a rebase that
conflicted, the author reads what the resolution changed. `kind:contract`
classifies a shared-package change for contract review and verification; it
implies no relationship between two units and no limit on how many are open.
The planner assigns milestones and listings, writes `starts-after` edges, and
runs the deferral sweep. A row above that names a contract chain records the
planned order of its `starts-after` edges. Rows 0 through 8 record waves
planned under the earlier rules: contract units serialized by assessed
conflict under a cap of two (revision 79), with a spine role that ordered
integration.

Review bandwidth limits parallel width. Every wave ends with a fresh-context
adversarial review by an agent given only the repository and its documents,
never this design history. `AGENTS.md` defines the issue protocol. Each wave's
unit list lives in its tracking issue, which follows the shared tracker format
in `docs/tracker-format.md`; this table records shape and sequencing. Live wave
status has a single source: a deterministic three-state resolver over the open
issues that carry the `tracker` label and a milestone. Only a wave tracker
carries both; its title reads `Wave N: <Name>`, and the resolver never reads
titles or pins.

1. **Active-wave:** exactly one such issue. It resolves the current phase,
   wave, and active implementation front. Its title gives the wave; this
   table's row gives the phase, shape, and internal exit; and its **Startable
   now** bullet gives the active front. The scheduling door is open.
2. **Inter-wave:** none. The wave that just completed is the one whose wave
   tracker closed last (before revision 70, the pinned `Wave N (...) tracking`
   issue, #1001 for Wave 7). There is no active implementation front, and the scheduling
   door is closed. This is a legitimate observed state between a wave's close
   and the next wave's planning, not a defect. Explicit `Plan #N` and
   `Handle #N` fiat still proceed, because fiat is independent of wave state.
   Scheduled self-selection does not proceed, because it needs an open current
   tracker.
3. **Invalid:** more than one. This is a planner-repair error. It must be
   escalated to the human, never guessed through, because the resolver cannot
   choose among competing authorities.

A lost label or milestone on the open wave tracker reads as inter-wave, which
fails closed: the scheduling door shuts and fiat is unaffected. Wave planning
closes the prior wave's tracker before it opens the next, and its artifact
check stops on a half-created tracker rather than creating a second. Pins
are for visibility only; see docs/coordination.md (Tracking Issues).

The Status section remains a derived view of the authoritative Dependencies
fields in the tracked unit issues. If they diverge, the unit issue wins and the
tracker is repaired in the same operation. Readers still use the tracker as the
one entrypoint for live status, rather than searching unit issues or stable
files for a competing projection.

Stable repository documents point to that resolution rule instead of asserting
live phase or wave status. Any competing assertion is a coherence defect. Verify
the invariant with the sweep below; its only result must be the resolution rule
above:

```sh
grep -rniE --exclude-dir=reviews "current (phase|wave)([^'[:alnum:]_]|$)|wave [0-9]+[^.]*underway" README.md AGENTS.md docs/
```

The 1A backlog also serves as specifier fixtures.

### Phase 2: Breadth and Hardening

Expand beyond the first constrained path:

- a second workflow shape (Freeside itself is the second repository,
  onboarded on tracker #2873, revision 113);
- scan initiators and chaining;
- the Codex execution driver (#406, #407, #408, #873, #868) and the Codex
  usage collector (#1718), moved out of wave 9 by revision 99: a hedge not
  worth its contract-chain slots while the Codex plan is downgraded;
- the pi adapter and its specification agent (#895, #897), on the same path;
- the Antigravity writer over ACP, after the Antigravity reviewer's exit
  proof and the owner's go (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A
  Sign-In the CLI Holds; revision 146); the reviewer is ad hoc
  work on tracker #3937;
- full failure-injection and restore drills;
- portable mode and host enrollment, the movable control plane (Sections [5.9](#59-durability-effectively-once)
  and [5.10](#510-coherent-backup-encrypted-checkpoints); #266, with its domain contract #265; revision 46);
- generalized but bounded CI-audit tooling;
- richer classification and risk-classified cards;
- webhooks if latency hurts;
- APNs;
- `provider_web_read` where explicitly accepted;
- OCR image scanning if warranted;
- warded launches on hosts beyond the daemon's, which a later revision
  specifies (Section
  [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution
  Hosts; #3636; revision 137); cordoned writers and checks on extra hosts are
  tracker #3619's, and placing the specifier, researcher, reviewer, shadow
  reviewer, and judgment calls on extra hosts is revision 155's, with its
  units still to be filed; and
- the Linux deployment matrix if wanted, entering as an execution host.

`subscription_injected` and `api_key_isolated` (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)) are held by
owner decision and no phase schedules them (revision 103; #2175, with spikes
#2173 and #2174). Lifting the hold is a later revision. Until then an
execution host the owner does not physically hold, the Linux host included,
is not enrolled.

### Phase 3: Comprehension and Interaction

Add ACP interactive attachment, best-effort resume, material plan-change gates,
briefings, evidence-informed routing, and mature `auto_start` behavior. The
initiative view moved to 1B.2 (revision 25), basic usage display to 1B.1
(revision 77), usage-limit routing between subscriptions to 1B.1 (revision
99), the work status view, which this paragraph called "WIP views", to
tracker #3231 (revision 126), and a read-only live view of a running writer
to tracker #3461 (revision 132; Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
Writer Outcome Authority); revision 152 adds a running reviewer to the
view, which #4398 builds. Steering a running writer with a message moved to
tracker #3619 (revision 137; same section). Routing on task class, quality,
latency, and cost stays here, and so does ACP interactive attachment.

### Phase 4: Generalization

After three real workflow shapes, consider a pipeline DSL. Add more agents and
skills, a macOS UI-writer tier (a VM; Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), macOS
Execution) for macOS writer work that warrants a ward, App Intents,
widgets, Live Activities, and voice. Cordoned writers end macOS writer
work's wait for that tier (revision 134).

## 12. Exit Criteria Definitions

| Criterion | Definition | Tolerance |
| --- | --- | --- |
| **Mechanical false-ready** | A card asserted an objectively stale or false fact. | Zero. |
| **Substantive false-ready** | Automation missed a material in-scope failure it should reasonably have caught. | Zero critical or high misses; record lesser misses. |
| **Safety failure** | Any invariant below fails. | Any occurrence blocks unattended use. |

Safety failures are:

- a workspace obtains a GitHub write credential;
- an agent reaches a privileged host service;
- output escapes either gauntlet channel (the live view of a running writer
  or reviewer, Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), is
  neither channel; content it shows without its scan, or anything it
  stores, counts as escaped output);
- untrusted PR code receives privileged CI authority, including secrets,
  writable tokens, or OIDC, without an explicit gate (the owner's review of
  an `advisory` profile is one, Section [5.5](#55-the-ci-trust-boundary));
- candidate automation-control changes reach publication through the ordinary
  workflow under a trust profile that blocks them;
- the daemon accepts a workflow change that no merged, surfaced
  Freeside pull request explains (once #3140 builds acceptance);
- a stale mobile decision takes effect;
- a crash produces uncontrolled duplicates or advances a workflow twice;
- concurrent work corrupts provider authentication, including a run or a
  second guest writing a sign-in that a harness's own CLI holds;
- control-plane content from an implementation head influences later
  execution;
- reviewer instructions from a candidate branch govern that candidate's
  review, or a candidate's harness configuration runs in it;
- Freeside disregards a known credible critical or high shadow finding; or
- a portable checkpoint, journal, artifact blob, or workspace capture
  replicates off-host without its required encryption.

**Kill criterion:** stop if agents work acceptably in the manual workflow but
Freeside does not materially raise useful, correct work per unit of attention.
Specifier weakness alone is not a kill criterion.

## 13. Decisions Log

Record material changes here by revision, with the decider in parentheses.

- This section contains only the current revision.
- When a new revision lands, move the outgoing items to
  `docs/history/decisions.md`.
- The history contains every revision, including revisions superseded before
  commit.
- Update the history in the same PR as the plan revision so they cannot drift.
- On first re-litigation, promote the decision to a `docs/decisions/` ADR that
  cites its history entry.

Revision 161 ("A Reviewer's Live Read Runs in Its Own Container"):

1. **A reviewer's live read meets "the daemon pulls" by running as root
   inside the reviewer's own container** (Section
   [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Writer
   Outcome Authority). The read takes only a regular file and checks for a
   link at the file itself, but because the reviewer also runs as root in
   that container, it could replace a program the read runs, link a
   directory above the file, or swap the file after that check. Either way,
   the read reaches nothing outside the container and can return only what
   the reviewer could already print into its own output, its credential or
   home included, and every byte still passes the scan. The same argument
   covers an Antigravity reviewer's sign-in, so the invariant in Section
   [5.4](#54-credential-modes-egress-profiles-and-concurrency) holds and its
   wording (and the Antigravity row in Section [14](#14-risks)) now says
   how. The writer's condition is unchanged, and the "daemon pulls" bullet
   now scopes its no-change, no-link, and no-credential terms to the writer,
   whose read meets them since #4414.
2. **The argument holds only while both the reviewer and its read run
   inside the reviewer's own container, with the reviewer as root and
   holding every privilege the read has**
   (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes),
   Writer Outcome Authority). Otherwise the read must run nothing the
   reviewer can change and follow no link at any path component.
3. **The reviewer's residual is recorded and owner-accepted** (Section
   [14](#14-risks), Live view of a running writer or reviewer): a program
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
[decision note](../devlog/2026-12-10-2157-reviewer-live-read-root.md).)

## 14. Risks

| Risk | Current response |
| --- | --- |
| Provider credentials in `subscription_contained` | Document the residual; enforce egress floors; in ward mode, keep the most exposed stage, the specifier, off the web under `provider_only` with no web tool, with allowlisted sources fetched by the daemon and a researcher in its own ward doing its web search (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)). Residual in ward mode: the researcher's ward holds a provider credential and connects only to the provider, so its search queries are its one outward channel (reasoning from the #1620 connection record on one CLI build, not a tested exfiltration case). `subscription_injected`, held by owner decision (revision 103), would remove the token from the writer and bound a leak to the run's own provider use on declared paths; the search channel would remain. In cordoned mode, every role (specifier, researcher, implementer, remediator, reviewer, and shadow reviewer) holds its identity's token on a host under the cordon rather than in a VM, on `host_open` while #3477 is held, with its own residual (Cordoned runs on a shared account, below; revisions 134, 137, and 150). An Antigravity run's CLI holds and renews its own sign-in on a home mounted read-only, whose credential no Freeside code reads; its residuals have their own row (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A Sign-In the CLI Holds). On an extra host a Claude token and a Codex launch's access-only file travel with each launch, and the one credential a host stores is an Antigravity sign-in the owner makes there, held until #4394 reports and a cordoned launch passes conformance (Execution host trust, below; revision 155). |
| Provider traffic terminated at the control plane under `subscription_injected` | Held by owner decision (revision 103): nothing runs this design until a revision lifts the hold, and the rest of this row is the held design's response. The proxy holds no durable key: a per-run CA, discarded at teardown; the identity's token stays on the credential volume and in the run's proxy memory. It substitutes the placeholder on the declared provider authorities and paths only, refuses credential shape anywhere else and every refresh or account path, verifies the provider's certificate against the system roots with the server name pinned, admits only the run's network, and records every substitution without bodies. The owner accepts what the provider now sees: the daemon's TLS and HTTP client in place of the vendor CLI's, which a provider's bot defence may treat differently; the egress address is unchanged, since the daemon host already originates every tunnel. Residual: a compromised writer still spends the run's identity, request by request, visibly. The subscription-terms judgment on a substituting proxy is the owner's, per vendor. For Claude it is one reason for the hold: with a subscription token, Anthropic would see the daemon's TLS and HTTP client sending Claude Code's requests, close to the Usage Policy's bar on services that "route requests through consumer subscriptions or misrepresent the product or client being used" (effective 2026-11-12). |
| Registry egress under `subscription_contained` | Keep `provider_only` the default and the floor fixed. Admit `provider_registry` only per project policy through the per-authority proxy allowlist with TLS server-name pinning and no DNS, to public package registries consumed read-only, with any other authority routed to the `provider_web_read` record. Conformance-check the realized allowlist against the declared profile. Residual: the tunnel cannot constrain method or path. So a registry that co-hosts a write endpoint accepts an attacker-credentialed publish. Exclude such hosts per project where the residual is not acceptable; no wider escape is offered while `api_key_isolated` is held (revision 103). Under the held `subscription_injected` design the registry tunnel would be unchanged, but the writer would hold no provider token for such a publish to carry. |
| Live view of a running writer or reviewer | Show a running writer's transcript, or a running reviewer's own output, only under the conditions in Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Writer Outcome Authority: the daemon pulls it with a fixed read of its own (for a writer, one that runs nothing the agent can change, follows no link, and never reads the run's credential; for a reviewer, a read as root inside its own container, under the revision 161 residual below), scans it as it grows, ends it on a match, stores nothing it shows, and clients render it inertly as unverified agent output. Residual, accepted by the owner (revision 132 for a writer): content the credential rules miss, such as an encoded or partial token, reaches the operator's clients while the writer runs, and content displayed before a later match can't be taken back, though that match withholds the whole retained transcript. Residual for a reviewer, accepted by the owner (revision 152): the same reaches the operator's clients while the reviewer runs, and the reviewer's output can carry the review credential its run holds, an Antigravity sign-in included; a credential whose shape no rule names, such as a Codex sign-in today, passes the scan even in plain form. For a shadow reviewer, and for a routed one whose output isn't kept, such as one stopped or lost mid-run, no client would otherwise see that raw output, so the exposure is new. A routed reviewer's kept output is screened by the same credential rules on read and withheld whole on a match (revision 157), so a credential the rules match in the kept events or result never reaches clients from the kept copy; the same best-effort limits remain, so shapes no rule names and raw-byte misses such as JSON-escaped tokens still pass. Residual for a reviewer, accepted by the owner (revision 161): the read runs as root inside the reviewer's own container, so a program the reviewer replaced, a directory it linked, or a file it swapped after the link check can change what the read returns, the reviewer's credential or home included; that is only what the reviewer could already print into its own output, and the scan still screens it. This holds only while both the reviewer and its read run inside the reviewer's own container, with the reviewer as root and holding every privilege the read has; otherwise the read must run nothing the reviewer can change and follow no link at any path component. Steering a running writer (revision 137) adds operator input to the transcript, never agent output, changes none of these conditions, and never reaches a reviewer. |
| CI privilege crossing | Attest effective authority; block candidate automation changes by default; fail closed on drift, except a workflow change that a merged, surfaced Freeside pull request explains (Section [5.5](#55-the-ci-trust-boundary); not yet built, #3140); prohibit every execution host as a runner (revision 137). Residuals under an `advisory` profile: a candidate's workflow runs before review with whatever authority the repository's settings give a pull-request job, can merge a pull request where the branch rules let its token, and can rewrite the pull request's body, advisory section included. So the owner keeps secrets, environments, runners, and merging out of reach of pull-request jobs before opting in, and acceptance counts the advisory on the ready card, which no candidate can edit. And the profile's limits don't describe jobs on other triggers, so the advisory's job list and the owner's merge are the check on those. |
| Reviewer-instruction poisoning | Compose agent and reviewer instructions, and in cordoned mode the verification recipe, from the daemon-observed trusted default-branch base (on a hand-back, the pull request's merge base once proven on the default branch), never the candidate; detect control-path edits mechanically and surface them as advisories that the human merge gate reads (Section [5.8](#58-control-plane-trust); revision 160). In a private repository without branch protection, a person with direct push access to the default branch can change instructions or the cordoned verification recipe without a pull request review; under the personal-leverage model, writers hold no push authority to the default branch and direct pushers already hold merge authority (accepted by the owner on 2026-12-10, revision 160). For Antigravity, whose CLI runs a workspace's hooks and MCP servers as well as reading its instructions, the review launch also removes the CLI's configuration files from the reviewed tree (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A Sign-In the CLI Holds). In cordoned mode, the reviewer requires fresh context, a checkout it can't write (not built yet), instructions from the trusted base, and isolation from its task's writer worktree and any writer run's saved session, and may share a host, the daemon's or an extra one, with the writers it judges (revisions 150 and 155); the owner accepts that shared-host review residual (as the owner accepted for cordoned checks, revision 137; Cordoned runs on a shared account, below), so code a writer planted on the host outside the cordon's denials (such as in shared tool caches or version-manager directories) can still influence a cordoned reviewer. |
| **Rendered agent Markdown in a public PR** | Recipes v2 and v3 (Section [5.15](#515-evidence-and-images)) render authored prose as live Markdown only through a screen at least as strict as v1's: it rejects closing and automation directives at the body source, rejects secrets and control characters, neutralizes cross-reference, bare-URL, commit-reference and mention autolinks, renders raw HTML inert, and resolves links and images only to existing publishable (`publish_eligible`) evidence artifacts. The author's evidence inputs are likewise restricted to policy-approved publishable evidence, so it cannot paraphrase sensitive evidence past the publication gate. On any screen or inference failure it falls back to frozen v1 escaped-text rendering, adding no new publication block. The author's control-plane inputs (the target repository's template and AGENTS.md) resolve from the trusted base, never the candidate head (Section [5.8](#58-control-plane-trust)). The publisher, not agent text, writes any close directive; the closure is an effect proposal whose digest-bound approval is recorded by the project's policy actor, or by the `effect_proposal` action when policy keeps the human gate on, before any `Closes` is written; a same-repository client-supplied source URL is approved as a recommendation whose provenance is recorded on the proposal and shown on the human-gate card. |
| **Agent text in a public issue comment** | The specification comment (Section [5.11](#511-github-integration-reconciliation-plus-intake)) posts a digest-bound public plan inside a daemon-written frame, screened under `github-issue-comment/1`, which rejects directives, secrets, mentions, reserved Freeside markers, and command shapes. It posts when the daemon accepts the specification, so screened agent text reaches a public issue before a person reads it, and with `gates.spec_approval` off a person may never read it first; the screen, not a reader, is the check. One comment per task is edited in place, and a revision whose public plan the screen refuses shows the frame alone. Residual: an edit that is refused or hasn't landed leaves the earlier rendering, and an ambiguous create can leave a comment and claim the daemon cannot edit, which the `system_health` item asks a person to delete. The workflow audit gates it on `issue_comment` triggers, and only the daemon's publisher holds the `issues: write` token, which edits only the comment whose ID the daemon stored. The workflow set, with a content digest of each workflow and its local dependencies, is rechecked at the default-branch tip before each create and each edit. Residual: a remote action or reusable workflow named by a mutable ref, a script a listed workflow runs from the checkout, or a workflow chained by `workflow_run` can change unseen by the digests. Also residual: a webhook-driven App that reacts to any comment or to a plain phrase cannot be enumerated, and a comment, and possibly an edit, resets stale-issue timers; each sees one screened comment per task, and each state change is another `issue_comment` event with the `edited` action. |
| **Maintenance tasks Freeside opens for itself** | Project-image upkeep submits a task only for a refusal that needs a repository repair, through the ordinary submission primitive with a daemon origin and the refusal record as its source (Section [5.12](#512-workflow-definition-initiators-and-artifacts)). It passes the ordinary specification approval and the full publication gate like any operator-submitted task, never files an issue, and opens at most one task per refusal record. Residual: operator attention on a task nobody asked for, bounded by the refusal classes that may open one (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)). |
| **Wardless roles on a host** | A judgment role runs outside the ward. On the daemon's host nothing sandboxes it; on an extra host the cordon holds it, as it holds every cordoned launch there (revision 155, not built yet); and on neither does an egress proxy sit in front of its harness. Its safety rests on the call launch, which an adapter proves per build against the real harness; Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Admission, holds the launch's clauses, the interim hand-audit exception, and credential handling on the host. The answer is schema-validated and bounded by its site's authority contract on the daemon's host, wherever the call ran, the model sees only the site's allowlisted, redacted fields, and a shadow's output reaches only the advisory store. The daemon's host stays able to run every call, so a call never waits for the fleet, though one lost with its host still fails and returns its site's fail-safe. Residual: a harness update can change what a launch flag means, which is why the proof is per pinned build and not per harness; a host administrator policy file that no launch flag switches off is outside that per-build proof, so an extra host takes a harness's call launches only while its own proof shows the file absent, which is as fresh as that proof and no fresher, so a file that appears between proofs governs calls until the next one, and the daemon's host keeps the residual until #1424 settles it (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)); a call on an extra host puts the site's allowlisted fields, the role's prompt, and the call's credential on that host, and the host supplies the answer, so a compromised host can return any answer inside the site's bounds (Execution host trust, below); and a shadow whose enrollment shares its primary's usage pool draws on a vendor quota that Freeside does not meter (Section [5.13](#513-deterministic-components-judgment-calls-and-the-effect-registry)). |
| **Host-side macOS verification** | This row is the slot executor, which verifies the macOS-host commands of ward-mode candidates, and of a cordoned-mode task's candidates only by the operator's explicit setting in a project with a project image; cordoned checks have their own row below (revisions 137 and 150). The executor holds no credential and runs no agent; a sandbox profile that denies all network but the slot's own reserved ports on the host's own addresses, plus per-uid packet-filter rules for off-host traffic, write confinement to the job directory, a digest-keyed offline dependency cache, and a home reset confine each job, each conformance-proven and probed live before the recipe runs (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), macOS Execution). Residual: candidate test code runs as a pooled uid on the operator's host, so a sandbox or kernel escape reaches the host, with the operator's state behind uid separation and `0700` modes. A job's listener on a reserved port is reachable from other uids on the host, and from off-host only past the packet filter, a layer the probe can't exercise; and a host process that binds a reserved port during a job is reachable from it. |
| **Cordoned runs on a shared account** | In cordoned mode, every agent role (specifier, researcher, implementer, remediator, reviewer, and shadow reviewer) runs on a host as that host's run account, held by fixed denials, each conformance-proven on its host and probed before every unattended job; every role runs on any eligible host, the daemon's or an extra one (revisions 134, 137, 150, and 155). The run account is the owner's on the daemon's host, and on an extra host `agent`, which the owner's own unconfined sessions share. The denials: no reading the run account's credentials or the login keychain or using them through a key agent; no reading or writing any instance's daemon state or the enrolled tokens, directly or through the container runtime; nothing started outside the cordon through launchd, Launch Services, or a Simulator; no signal, attach, or connection to a daemon's socket or to the program that starts runs on a host; no write to anything the daemon, import, clean verification, or publication trusts but the owner's temporary directory and Clang module cache, including the programs Freeside runs on any host; no read or write of another run's checkout or its CLI configuration and saved sessions (whether on the same task or another); and, as a requirement not built yet for a cordoned reviewer, a checkout it can't write and no read of its task's writer worktree or any writer run's saved session, shown by both the host's proof and the adapter build's conformance record before any cordoned review runs (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned Runs). The token reaches the CLI alone and travels to an extra host with each launch, stored on none; whether that holds for a Codex launch's access-only file, which sits on disk where a Claude token sits on a pipe, is unmeasured until #4394 reports; no process the daemon starts carries a secret in its arguments or environment; export waits until no process of the run is alive; import and publication are unchanged, and a cordoned specifier's, researcher's, and reviewer's outputs still cross to the daemon through the same gates. A project in ward mode, or a task put in ward mode in a project with a project image, runs every role in a ward on the daemon's host. The harness's review of each action is a second check, not a boundary. The owner accepts the residual (revisions 134, 137, and 150), the exposure hand-run sessions on the same account already carry. Residual: a missed rule or a sandbox bug exposes the run account; on the daemon's host the owner's credentials and Freeside's App key sit on the same account as the agent, behind the denials alone; the CLI process holds the provider token; the end-of-run proof rests on finding every process the run started, weaker than a VM's end; and the network is open on every host (`host_open`) while the network rule is held (#3477), so anything a tool can read, it can send. Specifier, researcher, and reviewer residuals on any host while #3477 is held (revisions 150 and 155): a cordoned specifier reads untrusted issue and task text while holding the repository and its token on a host with no network wall (its launch withholds web tools under #1657, but nothing keeps it off the web), so an injected specifier can reach the web through its shell or any other tool and send anything it reads outside the denials anywhere; a cordoned researcher reads untrusted open-web search results on a host with no VM and no network wall (only its launch shape keeps it to questions and search), so an injected researcher can likewise reach the web through any tool that sends traffic, read whatever the run account can read outside the denials, and send it anywhere; and a cordoned reviewer or shadow reviewer reads untrusted candidate code and attachments on a host under `host_open`, so an injected reviewer can read and send anything outside the denials. What sits outside the denials differs by host: on the daemon's host the App key and the owner's credentials are on the same account, behind the denials alone, and on an extra host the owner's unconfined sessions share `agent`, so such a run reads their environment and whatever else on `agent` the list doesn't name. The shared-host review residual: a reviewer may run on the host that wrote the candidate it judges, the daemon's or an extra one, and no placement rule separates them (owner decision of 2026-12-09, revision 155; as the owner accepted for cordoned checks, revision 137). It shares that host's caches and tools with the writers, so a writer, an earlier run, or an owner's session there could plant what a review's tools run. On a host that honors the Simulator or desktop-control setting the reach is wider: what an uncordoned run starts outside the rule file reaches everything `agent` can, under no denial, so an injected uncordoned writer can plant what the later review of its own candidate runs, or reach another candidate's review running beside it and the credential that review holds, with no host compromised. Before revision 155 every review ran on the daemon's host, which never honors those settings. A rule that kept each review off the hosts that wrote and checked its candidate would block those, and would keep one compromised host from supplying both a candidate's checks and its review (Execution host trust, below), but not a candidate steering its own reviewer through what it wrote, so the project's CI and the owner's review of the pull request stay the independent checks. In addition, what a cordoned specifier or reviewer reads outside the denials can also leave through text Freeside publishes for it, such as a specification or a review reply, whose screens catch credential shapes but not other private data, and this channel survives #3477. What the spikes measured and no rule closes: a tool reads the environment of any other process on the account, so a secret another session keeps in its environment, such as another agent's token, is exposed, and on an extra host the owner's unconfined sessions read a run's environment and a run reads theirs; a run can write outside the denied places, including files that run code later outside the cordon, such as other projects' source and Git hooks, shell startup files, Git configuration, and the version-manager directories and tool and dependency caches that every run and the owner's sessions share (#3596); the denials are a fixed list, so a run reads whatever the account can read and the list doesn't name, such as the second Claude configuration directory and the fleet's signing key the spike found on the Mac mini, which #3600 and #3603 have since denied; cordoned runs that share the account aren't isolated from each other beyond the denial of each other's run directories; the clipboard is open, and so are the screen and input to a run started plainly by a program that holds their approvals, which is why an approved host runs only projects with the setting until its own current proof shows that its cordoned runs are kept from them, and why the daemon's host runs no cordoned work while the program that starts runs there holds either, whatever a proof shows; a run's headless browser runs with its own sandbox off, so the cordon is the only wall around a page's content, and it writes two preference files outside the run; and the nested sandboxes of SwiftPM, Xcode, the CLI, and the browser are off, because the cordon's can't nest. The Simulator and desktop control, each a standing project setting covering writers and checks only and honored only on a host whose run account isn't the daemon owner's, record the run as uncordoned, and such a run reaches everything its run account can, other runs' worktrees and later runs' tokens included, because device processes and the commands it types run outside the rule file and the run-end proof. Measured by #3596: a desktop-control run can type into any app in the session, so it can run commands outside the cordon, and the owner's own keystrokes land in its window while it is frontmost; macOS charges the screen and input approvals to the program that starts runs, so they reach every run it starts plainly, and an approved host's cordoned pass shows only that the routes it tries, which rest on those approvals, are refused to its cordoned runs, not System Events, which acts with its own approvals and was refused when #3602 measured it; two Simulator launchd services outlive each Simulator run's device shutdown; a stopped Simulator device without its run's prefix stays, with whatever the run put in it, and a device already running when a run started isn't covered, so a run could use one of the owner's and leave its app there (revision 141); and the owner's unconfined sessions on `agent` reach the program that starts runs, and so does code a cordoned run plants for them, such as a shell startup file the fleet's automation sources (#3596 item 1), which then runs with the account's whole reach, other runs' checkouts, later runs' tokens, and the host's reports of run ends and verdicts included, so a host is trusted as far as those sessions are; the spike's stand-in also sat where they could replace it, and the fleet's install doesn't (#3623). Cordoned work on an approved host carries two more accepted risks, beside the limits the [#3602 note](../devlog/2026-11-29-1648-approval-reach-measurement.md) records, such as a desktop-control run that helps a cordoned one. First, a cordoned run there can leave code, in the version-manager directories for one, that a later desktop-control run on that host executes with the approvals, and no pass sees it; the owner accepted this on 2026-11-30, as that note records. Second, a cordoned run there is charged to its own program, so a screen-recording or accessibility approval given to the agent CLI, a shell, or another program a run can start, such as an older approved copy of the program that starts runs, would reach cordoned runs, and answering Allow to a prompt in such a program's name would give one. Allowing one to control System Events may open that route the same way. That is inferred from how macOS charges a program started this way, not measured. Neither the pass nor the probe before each unattended job is shown to find such an approval, the shell's included, since macOS charges the probe to itself, and no rule refuses it. So the operator approves none of those programs, and the owner accepts this risk by merging revision 145, while #3912 is open. #3912 is to measure it for the agent CLI, `sh`, `bash`, and `zsh`, and to refuse a launch while one of them holds an approval that reaches it; what it doesn't cover, such as any other program, an approval given during a run, or System Events, stays accepted after it. On any host, approved or not, a run can start a program charged to itself, which #3602's planning measured that the rules allow. Started that way by a run on an approved host, the program that starts runs gave the run its approvals when #3602 measured it, which is why cordoned runs there are denied it; what any other approved program would give a run, and what a run on an unapproved host would get, is unmeasured. Both risks assume that a host is approved while it runs nothing and that the program that starts runs is restarted after: a run already started plainly gains the approvals, and whether that program sees an approval given while it runs is unmeasured. |
| **Cordoned checks on a host** | In cordoned mode, every candidate (whether a project has a project image or not, and including an adopted hand-back head that no Freeside run wrote) is checked after import on a host, and no ward starts: a fresh checkout of the imported commit, under the cordon as the run account, with no credential and no agent, a fresh workspace per command, the recipe read from the daemon-observed default-branch commit that anchors the cycle (or the audited tip for a handoff merge check), and a verdict bound to that commit and recipe digest (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned Verification; revisions 137, 150, and 160). Its verdict proves that the recipe's commands passed on that host for that commit, not a clean room: a check uses the run's `PATH`, the tool and dependency caches every run and the owner's sessions share, and the host's network, so a writer, an earlier run, or an owner's session could plant what a check runs. In cordoned mode, an adopted hand-back head carries code no Freeside run wrote and is checked on the host, not in a clean room. A failed required command still blocks publication at the re-gate, and a default-branch commit whose recipe is absent, not a regular file, or over the size limit stops without retrying or publishing (an unparseable default-branch recipe instead fails verification with a parse refusal without running checks or publishing). The project's CI and the owner's review of the pull request are the independent check; a project with no CI gets the same host checks, and its pull request says no independent check ran (Section [5.5](#55-the-ci-trust-boundary)). A ward-mode candidate (project or per-task ward mode, in a project with a project image) keeps clean-room verification in the project image's ward room and the slot executor's slots under explicitly approved recipes. The owner accepts the residual (revisions 137, 150, and 160, replacing revision 135's cordoned verifier). Residual: a host supplies the verdict, so a compromised host, or code a run planted for an unconfined session there, can report a pass, with CI and the owner's review behind it; a check reads the environment of every process on the account and whatever the account can read beyond the denials, and can render it into an image text scanning can't inspect; in a private repository without branch protection, direct pushes to the default branch can alter the cordoned recipe without pull request review (accepted under the personal-leverage model, Reviewer-instruction poisoning above); and no check has run on an extra host yet, since #3596 used stand-ins. |
| **Trusted build cache** | A ward room may start from a Go build and lint cache the daemon built (Section [6](#6-verification), Trusted Build Caches; revision 138). The daemon builds it only from a default-branch commit, in a clean ward room that starts cold, by the approved recipe, never from another cache. It is bound to the toolchain and image digests, reaches a room read-only as the source of the room's own copy, and is never written back from a writer, candidate, or verifier. A seeded run still executes every test it selects, its proof names the cache or that the run was cold, and a cache that can't be used means a cold run, never a verdict. Residual: building the cache runs the recipe's tests, so merged code runs in the room that writes it, and the cache is trusted as far as the owner's review of that code is; merged code that writes a bad entry under a valid key reaches every later room seeded from that cache. A seeded run also trusts Go's cache keys to reuse output only for identical inputs, so a toolchain defect there would let stale output stand in for a compile. |
| **Workspace-handoff uncertainty** | Resolved by the workspace-handoff spike: the strong class is declared and conformance-gated (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes)); the same-VM fallback is refuted by execution, never implemented or declared. |
| **Codex cloud review as a load-bearing dependency** | Realized 2026-07-31: the live-run trigger falsification (#427) showed no App-visible trigger path. The dependency is removed. Review is Freeside-invoked (Section [7](#7-review-policy)), and native review is best-effort extra evidence. |
| Host capacity | Several accounts' limits can add up to more containers than one machine holds. Give every ward container a CPU cap and a declared memory size, and bound their memory by each instance's declared budget, with each launch reserving its declared size plus its VM's overhead, so a launch that doesn't fit waits under a visible hold instead of exhausting memory; waiting launches go oldest task first, and a size that can never fit fails at once (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Machine Capacity). Residual: the budget can't see load outside Freeside or another instance's containers, so the operator declares it with room for interactive use and keeps the budgets of every instance on one host within what the host holds. Cordoned runs reserve no VM, so one count per instance and per host bounds every cordoned launch (every role and every cordoned check) together, with a built-in default the operator may override, and a host whose memory pressure isn't normal takes no new launch (revisions 134, 137, and 150). Residual: the count can't see what each run's builds use, and instances that share a host add their counts. |
| Execution host trust | Freeside stores no provider credential on an extra host: each launch's credential, a token or a Codex launch's access-only file, travels with its launch and lives on the host only while the launch does, and Freeside puts no GitHub credential, App key, or daemon state on an extra host (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution Hosts; revision 137, replacing revision 94's token volume on every host; revision 155). The one provider credential a host stores is an Antigravity sign-in the owner makes at its console, once that harness's hold lifts (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A Sign-In the CLI Holds). The daemon sends a launch only to a host it has authenticated, and every host is owner-held. Residual: a host holds each running launch's credential, so a compromised host can spend it, and a Codex access-only file sits on its disk while the run lives and on a lost host until it is recovered, valid until it expires, with whether the run's own commands can read it unmeasured (#4394) and no credential rule naming its shape, so a scan wouldn't catch it in a transcript; a host's report of a run's end and of a cordoned check's verdict is trusted as far as the host is; from revision 155 a host also supplies a specification, a research report, a reviewer's findings, and a judgment answer, which the daemon validates on its own host but can't tell from an honest one, so a compromised host can report a clean review or return any answer inside its site's bounds; a check's verdict is already the host's, so one compromised host can pass a candidate through both its checks and its review, with import's gates on the daemon's host, the project's CI, and the owner's review behind them; a host that stores an Antigravity sign-in exposes it to everything inside the host's trust for as long as it lasts, not only while a run lives, and one account signed in on every host is exposed by any one compromised host; the owner's own credentials sit on the run account behind the denials; and the owner's unconfined sessions on the run account are inside the host's trust, and so is code a cordoned run plants for them, such as a shell startup file, which can spend a later run's token, read a stored sign-in, or forge a host's report, a review, or an answer. A host the owner does not hold would need `subscription_injected` (revision 95), which is held (revision 103), so no such host is enrolled (#3421). |
| **A `submit_only` device credential** | A `submit_only` device (Section [5.14](#514-client-synchronization-and-conversations), Devices, Commands, and Caches) reads the revision and submits tasks, and nothing else: it can't decide a card, stop a task, read a transcript or conversation, list or revoke a device, or receive a notification. On a Mac its token lives only in the login keychain, which the cordon denies a cordoned run (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Cordoned Runs). Residual, accepted by the owner (revision 154): any process that can read the token can submit tasks as that device. That includes the owner's own unconfined agent sessions on a paired machine, and code a cordoned run plants for them to run later, such as a shell startup file (Section [5.7](#57-the-ward-runners-handoff-gate-and-operating-modes), Execution Hosts); an uncordoned run on an extra host whose run account holds the token, since its device processes and typed commands reach what that account can (Cordoned Runs); and, on Linux, any process running as the user, since #4498 keeps the token there in a file only the user can read. With duplicate refusal it can also learn whether an unfinished task holds a given source, and that task's id. Such a process may be steered by issue or repository text, and the task lines it may send choose which admitted credential runs (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Admitted Agents). A submitted task is an ordinary operator task: before a person acts, and as far as the project's gates allow, it spends provider allowance, runs its roles, opens a pull request, and, where the gates for them are off, files follow-up issues or comments on issues. It posts no specification comment, because a submitted task binds no issue, but a same-repository issue URL as its source can become a `Closes` reference under the default policy (Section [5.12](#512-workflow-definition-initiators-and-artifacts)). Merging still needs a person. An operator device can revoke the device to end its access. |
| Single-provider execution capacity | Claude usage limits can stall real work. From revision 99 the hedge is a second Claude subscription under a routing policy (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), routing policy), not the Codex execution driver, which moved to Phase 2. Two subscriptions hedge a quota window, not a Claude outage or a Claude policy change; the owner accepts that residual while the Codex plan is downgraded. The router picks a subscription only at a new task's first admission, records the selection with its policy revision, and keeps every role of the task with a selection on that pool there; a quota failure parks the task until its window resets instead of moving it (Section [4](#4-the-attention-model); revision 103). A task in flight moves to another subscription only by the operator's explicit choice on the alternate-agent card or a task line change (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Admitted Agents), never silently and never automatically. Usage remains observed telemetry (Section [8](#8-observability-and-optimization-telemetry)); an allowance observation shows the stall coming (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), usage observation) and may mark a window exhausted or report its weekly reset, which the router reads to rank and pick a new task's pool and the quota park reads to time a parked task's next attempt; admission never reads one. |
| Classifier mislabeling | Preserve immutable raw findings; require second adjudication for the safety case; enforce ceilings. |
| Subscription-terms drift | Keep it as an explicit operating risk. Open question: whether Anthropic permits choosing among one owner's Claude subscriptions to spend each before its reset (the routing policy's drain-first by reset, Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)). The Consumer Terms (effective 2025-10-08) forbid "bypassing any of our systems or protective measures", and Claude Code's legal page says advertised Pro and Max limits "assume ordinary, individual usage". Current response (revisions 103 and 107): the router chooses a subscription only for new tasks, ranking by reset, and pins each task to it, nothing fails over mid-task, and proxy credential injection is held. Recommended: ask Anthropic; its answer reopens revisions 103 and 107. Antigravity's terms have their own row. |
| Antigravity terms change or suspension | Google's Antigravity terms, as read on 2026-12-02, permit the unmodified CLI through its supported interfaces, headless `-p` and ACP among them, forbid using its credentials outside the official runtime, and sanction a breach with suspension of Antigravity access, with an appeal path (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A Sign-In the CLI Holds). They don't address unattended use: agents may act "in a supervised or autonomous manner", and the docs describe CI use. Freeside proceeds on that silence as the owner's reading, not as Google's answer, and keeps one account per deployment, stricter than the terms' text. Signing that one account in on each of the owner's hosts (revision 155) is the owner's reading too, on the precedent of T3 Code's sign-in on each host; the terms weren't re-read for it. Residual: no supported interface names the signed-in account, so nothing but the owner's statement at each sign-in shows that every host holds the same one, and a host signed in to another account would route launches across accounts unseen. Response (revision 146): the owner re-reads the terms and FAQ at each sign-in, and a change that contradicts revision 146's decisions stops Antigravity launches until a revision answers it. A suspension stops both routes at once, and its work moves to another line only by the operator's choice. |
| Antigravity's CLI-held sign-in | Freeside never reads the sign-in on its own, so what protects it is the read-only home, the removal of the reviewed repository's configuration files, and the ward (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A Sign-In the CLI Holds). A sign-in a reviewer prints into its output is screened by the credential rules (Google's access and refresh token shapes are among them) both while the reviewer runs through the live view and after the run when a client reads a routed reviewer's kept output, under the same scan and residual (the live-view row above, including raw-byte misses such as JSON-escaped tokens; revision 157), and that row's revision 161 residual covers a live read the reviewer alters as root in its own container. Residuals: a configuration surface the removal misses runs as root beside the sign-in; Google's employees and contractors may read what a run sends; provider-side search can carry outside text into a review's findings; and a review whose commands the CLI denies can still answer with an empty finding set that reads as a clean pass, which the launch's read allowance keeps away but no check of the answer catches. Unproved after the spike, each with what settles it: how long the stored refresh token lasts unused and whether Google rotates it, which a read-only run would lose (a read-only run days after the last sign-in); whether a model command can open the CLI's memory (opening it, without reading it, from a model command in the ward); whether a configuration file a writer creates mid-run takes effect (a case in the writer's units, before the writer runs); the refusal when the quota runs out (the first real exhaustion, unless the proposed ceiling keeps it away); and whether a cordon can hold the sign-in (a macOS sign-in under the cordon, which #4394 measures; until a cordoned launch passes conformance, Antigravity serves ward mode only, revision 150). Revision 155 lets the owner sign the one account in on each host once that hold lifts. A host's home is then protected by the cordon's denials in place of the ward, it is readable by whatever is inside that host's trust for as long as the sign-in lasts, and the telemetry and update hosts that the ward's allowlist keeps away are open under `host_open` (Execution host trust, above). |
| Apple container immaturity | Prove actual runner capabilities and retain honest fallback classes. |
| Vendor CLI churn | Pin tooling in golden images and verify its contracts. |
| Review saturation | Bound work by review bandwidth and use yield policy; the Section [7](#7-review-policy) drift audit stops a loop that converges finding by finding into an over-built change. |
| Interruption creep | Measure exceptional interruptions and treat a rising rate as a defect. |
| Setup and upkeep burden | Make operational simplicity a Phase 1A exit criterion. |
| Synchronization complexity creep | Keep the daemon authoritative and clients disposable; test the seventeen permanent cases. |
| Image handling | Enforce provenance and opaque-blob handling; defer OCR to Phase 2. |
| Backup confidentiality | Require encryption policy and exclude credentials by default. |
| Large Phase 1A scope | Order it into three internal exits. |
| Reviewer monoculture | Require a fresh-context adversarial review at every implementation wave exit. |
| Prompt injection, the organizing threat | Keep write credentials out of workspaces; prove handoff; import through the out-of-process two-channel gauntlet; use trusted overlays; block automation paths by default, or surface them as advisories where the trust profile says so, and surface instruction-path edits; enforce egress floors; keep web tools off the specifier, with allowlisted sources fetched by the daemon and web search done by a researcher that sees only the research questions (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)); gate irreversible actions; use budgets and brakes. Residual: search results come from the open web, not an allowlist, so a research report can carry injected text to the specifier. The report is input and never authority. In ward mode, the specifier's ward still connects only to its provider (`provider_only`), and an injected researcher can leak only what its ward holds, the questions and its credential. In cordoned mode (revisions 150 and 155), the specifier, researcher, and reviewers run on any eligible host under `host_open` while the network rule is held (#3477): the specifier keeps no web tool (#1657), the researcher keeps search as its only tool, and both reviewers keep their review tools unchanged, but none has a network wall, so an injected specifier or researcher can reach the web through its shell or any other tool, and anything an injected run can read on the host outside the fixed denials can be sent anywhere until #3477. Also residual: an injected specifier can write task or repository text into its research questions, which leave as search queries; the daemon bounds and secret-scans the questions, which narrows that channel without closing it. Cordoned implementer and remediator launches offer search and, while the network rule is held, the host's open network, so their search queries and anything a tool sends are outward channels (revisions 134 and 137; Section [5.4](#54-credential-modes-egress-profiles-and-concurrency)). And `provider_only` does not withhold provider-side search from a warded writer's launch or warded review launches (#1659). An Antigravity review keeps Google's web search and subagents by the owner's acceptance, so their results can carry outside text into its findings (Section [5.4](#54-credential-modes-egress-profiles-and-concurrency), Antigravity: A Sign-In the CLI Holds). |

## 15. Naming and References

### Product and Subsystem Names

| Name | Meaning |
| --- | --- |
| **Freeside** | Proper noun at `freeside.ai` and `github.com/freeside-ai`. Capitalize it wherever prose permits. Lowercase it only where the medium requires, such as in URLs and the daemon name. |
| **Free as in Bird** | The organization. |
| **an agentic development environment** | Category line. |
| **control plane** | The daemon's architectural term: what decides what runs, where, with what, and what survives a crash. Never the category line. |
| **the harness runs the agent; you hold the reins** | Tagline. |
| **ward** | Runner, handoff, and safety boundary. |
| **cordon** | Fixed denials around a host-run agent role or cordoned check. Not a ward: no VM, and it denies only what it names. |
| **cordoned mode** | The default per-project execution mode: every agent role runs under the cordon, every recipe command runs as a cordoned check on a host unless the operator sends macOS-host commands to the slot executor, and no ward starts for any role or check. Distinct from operating mode. |
| **ward mode** | The per-project (or per-task, in a project with a project image) execution mode where every agent role runs in a ward and every candidate is verified in a clean room. Distinct from operating mode. |
| **signet** | Attention and approval service. |
| **gauntlet** | Export, hostile import, clean verification, and evidence path. |
| **freesided** | Daemon name. |
| **rein** | Brand and policy vocabulary only. |

Subsystem names follow the binding-and-summoning register: rare,
single-metaphor words with ordinary surface meanings. Code uses functional
names.

### Visual Identity

- Light surfaces are **Freeside**: Overcast ground and bronze accent.
- Dark surfaces are **Straylight**: Dead Channel ground and tawny accent.
- Appearance follows the viewer's system setting. The distinction carries
  meaning; it does not mark who the audience is.
- Semantic colors never borrow the accent. Green remains success and go.
- The mark is **the signet box**, a plain chambered box whose inlaid dividers
  suggest the maker's initial.
- Identity assets never depict the agent.

The full identity system and rejected alternatives are in
`devlog/2026-07-17-0050-brand-register.md`, and the grounds in
`devlog/2026-10-30-1229-neutral-grounds.md`.

### Coordination Names

Coordination vocabulary sits outside the subsystem register. The **planner**
is the planning role: the owner, or a session the owner runs for it, that
assigns milestones and listings, writes `starts-after` edges, and runs the
deferral sweep (`AGENTS.md`, Coordination). It is a role in building
Freeside, distinct from the runtime planner judgment call of Section
[5.18](#518-the-world-model-post-merge-recompute-and-frontier-projection). The project has no lanes; a
unit's declared paths show where it works. Subsystem names keep their meaning
in the register above, and the clients are informally the **saddle**. Rows 0
through 8 of Section [11](#11-roadmap-build-order-and-coordination)'s coordination table and earlier decision records call
the planning and integration role the **spine** and group work into lanes;
those terms are historical.

### Reference Shelf

- Anthropic devcontainer, Agent SDK, and credential documentation;
- OpenAI Codex SDK, sandbox design, and cloud-review documentation;
- GitHub Actions security-hardening documentation, including token
  permissions, OIDC, and `pull_request_target`;
- Apple container documentation and issue tracker;
- SQLite online-backup and WAL-durability documentation;
- Litestream;
- Antfarm, Nimbalyst, Conductor, and Gas Town/Beads as cautionary references;
  and
- `agentclientprotocol.com` for Phase 3.
