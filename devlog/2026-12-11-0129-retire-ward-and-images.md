# Retire Ward, Project Images, and `macverify`

Chose to retire Ward VM execution, managed project images, agent bases,
trusted build caches, and `macverify` verification slots; make the OS-native
cordon the only built-in execution model; accept `host_open` explicitly for
all roles and checks; preserve six cheap structural seams so a cleaner VM
runner can slot back in later; and accept Claude-only review temporarily
while prioritizing cordoned Antigravity (Neon) and Claude cross-review over
porting Codex review. Plan revision 163 updates the Contents list and
Sections 1, 2, 3.1 to 3.4, 4, 5.1 to 5.9, 5.12 to 5.16, 6, 7, 8, 10, 11, 12,
13, 14, and 15 of `docs/plan.md` (#4620, tracker #4634).

## Owner Decisions (2026-12-10)

All four decisions below were made by the account owner in chat on
2026-12-10 and recorded on #4620 and tracker #4634.

1. **Retire Ward, project images, and `macverify` (superseding revision 150
   decision 1).** Chose making the OS-native cordon the only built-in
   execution model, retiring Ward VM execution, managed project images,
   agent bases, trusted build caches, and `macverify` slots, and defining
   Goal 9 verification as cordoned host checks plus repository CI plus the
   owner's GitHub merge gate (ending local clean-room verification), over
   keeping two per-project execution modes (`cordoned` and `ward`) and
   maintaining project images and `macverify` slots. Because live runs
   under #3475 showed remaining warded stages costing up to 14.8 GB of ward
   VM memory during verification plus five specifier retries
   from concurrent ward handoff failures (#4357), and #4003's record showed
   project-image builds taking about 27 minutes whenever image inputs
   change (and 61.1 minutes of build steps on `prod` across four attempts,
   three failed and one passing at 23.1 minutes, for one admitted image
   after #3987). The record gives no separate comparative reason for
   retiring `macverify` slots beyond retiring clean-room verification
   under one cordoned execution model (flagged for the PR's Review Notes so
   the owner can add one if needed).
   - *Decider:* owner (2026-12-10).
   - *Revisit when:* a workload genuinely needs a VM wall or local
     clean-room verification that cordoned host checks, repository CI, and
     the owner's GitHub merge gate do not cover, or a cleaner VM runner is
     ready to slot into the preserved seams.

2. **Accept `host_open` explicitly for every role and check.** Chose
   accepting `host_open` plus repository CI plus the owner's GitHub merge
   gate for every role and check of every task under the personal-leverage
   model, keeping #3476 and #3477 fenced as optional later hardening, and
   requiring #3686 (`launchctl setenv` containment) before the `prod`
   cutover (#4617), over blocking Ward retirement on host-side egress
   filtering (#3477) or keeping a network wall through Ward. Because under
   the personal-leverage model, repository CI and the owner's GitHub merge
   gate are the independent check, and #3476/#3477 are optional later
   hardening; #3686 is required before cutover because `launchctl setenv`
   sets the environment of every job `launchd` next starts in the
   account's domain and would let a cordoned run reach the host launcher
   or installed daemon at its next start (#3686).
   - *Decider:* owner (2026-12-10).
   - *Revisit when:* extra hosts run and #3476/#3477 are reconsidered, an
     exfiltration or prompt-injection incident shows `host_open` is
     insufficient, or Freeside runs material the owner does not trust.

3. **Preserve six cheap structural VM seams.** Chose preserving six narrow
   structural seams (listed by Go identifier below) while deleting Ward,
   project images, build caches, and `macverify`, over deleting every
   backend-class and isolation abstraction or keeping Ward as dormant
   code. Because the six seams are cheap to keep and let a cleaner VM
   runner slot back in later (estimated 2 to 4 weeks on tracker #4634)
   without rewriting stored rows, historical decode tests (#3110), or the
   stage and verification boundaries.
   - *Decider:* owner (2026-12-10).
   - *Revisit when:* a later VM runner needs a different seam shape, or
     the project decides never to add a VM runner and drops the seams.

4. **Accept Claude-only review temporarily and prioritize cordoned
   Antigravity (Neon) and Claude cross-review.** Chose accepting
   Claude-only review temporarily so Ward deletion is not blocked,
   deferring porting Codex review (`codex_review*.go` and its Ward auth
   store) off `internal/ward`, and prioritizing cordoned Antigravity
   (Neon) and Claude cross-review on #3937 (gated on #4394), over blocking
   Ward deletion on porting Codex review or keeping Ward alive for Codex
   credential storage and parsing. Because Claude-only review unblocks
   Ward deletion immediately while the owner prioritizes Antigravity and
   Claude cross-review. The record states this priority without a separate
   rationale for preferring Antigravity over porting Codex first (flagged
   for the PR's Review Notes if the owner wants to record one).
   - *Decider:* owner (2026-12-10).
   - *Revisit when:* #4394 reports that Antigravity cannot keep its
     credential from a run's commands under the cordon, or cross-provider
     review needs Codex back and its port off `internal/ward` is scheduled.

## Six Preserved VM Seams (Go Identifiers)

`docs/plan.md` states these six seams in architectural terms only (AGENTS.md,
What Belongs in the Plan). At `6c42d1a0d` (matching the grounding commit
`684067019`), their Go identifiers are:

1. `AllRunnerBackendClasses` (`daemon/internal/domain/conformance.go`):
   keeps `BackendFreshVMReadOnlyVolumeHandoff` so historical rows decode
   without a data rewrite. `BackendCredentialFreeHostVerification` (the
   slot executor's class) is also in `AllRunnerBackendClasses` and appears
   in stored verdicts; the plan requires stored records under any retired
   class to remain readable, and #4624 decides which entries stay in the
   slice.
2. `ExecutionMode` and `ExecutionModeWard`
   (`daemon/internal/domain/execution_mode.go`): keeps `ExecutionMode` as
   an enum with `ExecutionModeWard` still accepted by `valid()` for stored
   rows and `#3110` decode compatibility, while admission refuses `ward`
   mode.
3. `exec/stage` runner-class port map (`daemon/internal/exec/stage/cordon.go`):
   replaces `runnerClassOf` (which today treats an empty `RunnerClass` as
   warded) with a runner-class port map defaulting to Cordon.
4. `verify.Room` and `Placement.IsolationClass`
   (`daemon/internal/verify/room.go`): keeps the verification room
   interface and its placement isolation class.
5. Capability and conformance vocabulary plus `CredentialMode` and
   `EgressProfile` on `StartSpec` (`daemon/internal/exec/driver.go`):
   keeps the capability names, per-class conformance table, and the
   credential-mode and egress-profile fields on `StartSpec`.
6. `ImageRef` (`daemon/internal/domain/execution.go` and
   `StartSpec.ImageRef`): kept nullable on admissions and start specs.

## What This Supersedes

This note edits no historical decision note; each superseded note stays as
the record of its time.

- **`devlog/2026-12-09-0934-cordon-every-role.md`:** supersedes decision 1
  (two execution modes, `cordoned` and `ward`) and the ward-mode and
  slot-executor defaults (keeping ward mode for projects with a project
  image, tightening a task's mode toward ward mode, keeping image and
  build-cache upkeep, and keeping the explicit slot-executor setting).
  Decisions 2 through 5 (every role and check runs cordoned, adapter
  conformance gates every cordoned launch, `host_open` without waiting for
  #3477, and shared-host cordoned reviewers) remain aligned with this
  revision and are extended to every task; decision 6 (keeping newly cordoned
  roles on the daemon's host) was already superseded by revision 155.
- **`devlog/2026-10-26-1057-project-image-upkeep.md`:** superseded in full.
- **Other notes whose decisions end with Ward, project images, trusted
  build caches, `macverify`, and the VM memory budget:**
  - Project images and agent bases:
    `devlog/2026-07-26-2011-agent-claude-and-project-images.md`,
    `devlog/2026-07-26-2130-project-images-belong-to-onboarding.md`,
    `devlog/2026-07-27-1030-reusable-project-image-builder.md`,
    `devlog/2026-08-01-2250-codex-agent-image.md`,
    `devlog/2026-08-03-1439-codex-project-image.md`,
    `devlog/2026-10-06-0758-project-image-environment-compatibility.md`,
    `devlog/2026-10-21-1342-go-project-images.md`,
    `devlog/2026-10-26-2241-admitted-image-pointer.md`,
    `devlog/2026-11-26-0940-agent-base-upkeep.md`,
    `devlog/2026-11-28-1520-specifier-agent-base-setting.md`,
    `devlog/2026-11-28-2330-retire-project-image-registries.md`, and
    `devlog/2026-12-10-2335-skip-rebuild-when-turn-held.md`.
  - Trusted build caches for wards:
    `devlog/2026-11-28-0909-trusted-build-caches.md`,
    `devlog/2026-11-29-0115-warm-verification-caches.md`, and
    `devlog/2026-12-09-2359-writer-build-cache-seed.md`.
  - `macverify` slot executor:
    `devlog/2026-11-09-0700-macos-slot-launch-path.md`,
    `devlog/2026-11-09-0901-macos-executor-install.md`,
    `devlog/2026-11-09-0909-macos-swift-cache.md`,
    `devlog/2026-11-09-1830-macos-conformance-probe.md`,
    `devlog/2026-11-09-2207-verification-room-selection.md`,
    `devlog/2026-11-10-1256-macverify-reference-host-fixes.md`,
    `devlog/2026-11-11-1218-host-slots-quarantined-notice.md`,
    `devlog/2026-11-11-1815-deputy-macos-verification.md`,
    `devlog/2026-11-11-2151-macverify-tolerate-temporary-items.md`, and
    `devlog/2026-11-12-1107-macos-job-loopback-ports.md`.
  - VM memory budget:
    `devlog/2026-11-03-1525-runtime-memory-budget.md`,
    `devlog/2026-11-29-1210-composed-memory-waits.md`, and the VM memory
    budget clauses of `devlog/2026-09-28-1800-capacity-scheduling.md`.
  - Cordoned Codex review (unserved once Ward's auth store and review
    parsers are deleted, until its deferred port off `internal/ward`):
    `devlog/2026-12-10-1846-cordoned-codex-review.md`.

## Defaults Chosen in Planning and Implementation

Each default below fills a detail the owner's four decisions left open; the
owner can change any of them in review.

- **Delete Ward-era mechanism text instead of keeping it as a held design**
  (planning default). The plan states what Freeside commits to now, retains
  the six VM seams and capability vocabulary with no built-in VM backend,
  and points at the prior revision by commit for Ward-era code not yet
  removed.
- **Retitle four headings while keeping section numbers** (planning
  default): §3.1 becomes "Autonomy Inside the Boundary", §5.6 becomes "The
  Gauntlet: Workspace Handoff, Import, and Verification", §5.7 becomes
  "Runners: The Cordon, Handoff Gate, and Operating Modes", and "The First
  Ward Gate" becomes "The Handoff Gate".
- **Keep `cordoned mode` as the name of the one built-in execution mode**
  (planning default), so the stored `ExecutionMode` enum and historical
  references remain unambiguous.
- **Take revision 163, citing revision 162 for code not yet removed**
  (owner decisions of 2026-12-11, in the hand-back reworks). Revisions 158
  (#4594), 159 (#4660, launcher-build matching), 160 (#4662,
  default-branch recipe anchoring), 161 (#4593, a reviewer's live read
  in its own container), and 162 (#4668, cordoned runs kept across a
  matching update) landed first, so this revision takes 163. Code not
  yet removed stays under revision 162 at `092614618`, the last revision
  before this retirement. Revision 159 revised the launcher build closure
  that includes `internal/ward`, revision 160 revised the project-image and
  cordoned-mode rules the remaining code already follows, revision 161
  recorded why the Ward reviewer's live read meets the "daemon pulls"
  condition, and revision 162 revised the update drain that ward runs
  still hold, so an earlier pin would point that code at rules later
  revisions changed.
- **Keep revision 161's reviewer-read argument to Ward only** (owner
  decision of 2026-12-11, answering #4661's hand-back, plan revision 163
  decision 5). Chose restating the strict rule for any reviewer's live read
  (it runs nothing the reviewer can change and follows no link at any path
  component) over keeping revision 161's root-in-own-container argument in
  the cordon-era text. That argument holds only while the reviewer and its
  read both run inside the reviewer's own container, which
  `devlog/2026-12-10-2157-reviewer-live-read-root.md` names as its revisit
  condition, and a cordoned review has no container. At `41eb7dbbb`, only
  `ward.CodexReviewSource` implements the live read, and Ward's Codex,
  Claude, and Antigravity reviews all run through it; the class dispatcher
  in `daemon/internal/daemoncompose/cordon_review.go`
  (`ReadLiveReviewTranscript`) answers every other source with no live
  view. Revisit when a cordoned review source gains a live read.

## Pre-Push Review Findings

A fresh-context reviewer, told to refute, read the revision before push.
Its findings changed the text in these lasting ways:

- **No unproven cordon guarantee.** The token-store denial (#4621) and
  `launchctl setenv` containment (#3686) are stated as pending work, not
  added to the cordon's proven denial lists, since neither is in
  `daemon/internal/cordon/doc.go` yet.
- **Non-Ward commitments kept.** The researcher's no-full-page rule (#1620)
  and the `provider_registry` publish block and registry criterion survive
  the deletion of the Ward text around them.
- **Recipe approval left to #4612, then absorbed.** The plan kept the
  operator's own edit as the way recipe approval changes and said only that
  the image-policy adoption card is retired with image upkeep. #4612 then
  landed first as revision 160 (#4662), so this revision carries its
  default-branch recipe anchor into the restructured Sections 5.7 and 5.8
  and drops the deferral.
- **Resume stays as built.** The cordon's resume rule is a journalled
  session ID with no second process while a predecessor may exist; Ward's
  fork-resume is a requirement not yet built.
- **Residual named in full.** With Antigravity review Ward-only today, no
  cross-provider review of any kind exists until #4638 or the Codex port.

Found outside this unit: #4617's Dependencies field doesn't list #3686,
which decision 2 requires before the cutover.
