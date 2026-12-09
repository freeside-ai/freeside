# Cordon Every Agent Role Under Two Execution Modes

Chose to replace the writer-only cordon split with two per-project execution
modes, **cordoned mode** (the default) and **ward mode**, where every agent
role (specifier, researcher, implementer, remediator, reviewer, and shadow
reviewer) and every verification check follows the mode, with no mixing. Plan
revision 150 updates Sections 1, 2, 5.1, 5.3, 5.4, 5.5, 5.6, 5.7, 5.15, 6, 7,
10, 11, 13, 14, and 15 of `docs/plan.md` (#4380, tracker #3462).

## Correction to the 2026-11-19 Record

The 2026-11-19 record (#3464's body and
`devlog/2026-11-20-2237-cordoned-runs.md`) misstated the owner's decision. It
recorded cordoned runs as writer-only and kept the ward "for verification and
for runs that warrant a hard wall", and plan revision 134 followed that record
by cordoning only the implementer and remediator while listing the specifier,
researcher, and reviewers as staying warded until a later revision.

On 2026-12-09, the owner corrected the record: "The goal was to have EVERYTHING
on cordon." This note supersedes `devlog/2026-11-20-2237-cordoned-runs.md` on
the role split. The old note stays unchanged as historical record.

**Evidence from #3475.** The live run in #3475
([record](https://github.com/freeside-ai/freeside/issues/3462#issuecomment-7541290614))
ran six cordoned writers at once with normal memory pressure and flat swap. The
cost came from the remaining warded stages: five specifier retries from
concurrent ward handoff failures (#4357) and up to 14.8 GB of ward VM memory
during verification and review.

## Owner Decisions (2026-12-09)

1. **Two execution modes, no mixing.** Chose two per-project modes (cordoned
   mode as the default, where every role runs under the cordon and every
   recipe command runs as a cordoned check; ward mode, where every role runs
   in a ward and candidates are verified in a clean room), keeping only the
   existing per-task override to ward mode in a project that has a project
   image, over mixing cordoned writers with warded specification, research,
   and review stages or inferring trust from inputs. Because the owner's goal
   is to run everything on cordon, and mixing modes kept ward VM memory and
   ward handoff failures in every run (#4357, #3475). A run is warded only
   when its project or task is in ward mode, never by whether the owner is
   present.
   - *Revisit when:* a real workload needs one stage warded inside an
     otherwise cordoned-mode project without moving the whole task to ward
     mode.

2. **Cordoned mode starts no ward.** Chose running every recipe command,
   including commands that name the project image's room, on the host as a
   cordoned check in cordoned mode over keeping project-image commands in a
   ward on the daemon's host. Because starting a ward for verification kept up
   to 14.8 GB of VM memory in #3475 and defeated running a project without
   wards. Whether Freeside's own project switches to cordoned mode and what
   happens to its `history` recipe commands stay with #4003.
   - *Revisit when:* host-run verification proves too noisy or unreliable even
     with the repository's CI and the owner's review as the independent check.

3. **Adapter conformance gates every cordoned role and harness.** Chose
   applying the existing admission rule (`docs/plan.md` §5.4, Admission,
   "Proved"), requiring a passing conformance record per adapter build that
   covers the cordoned launch and refusing review under a visible hold when
   none exists, over running a new spike or silently falling back to a warded
   reviewer. Because silent class changes hide safety and capacity behavior,
   and the existing conformance gate already proves each launch per build.
   Until a cordoned Codex review launch passes conformance, a cordoned-mode
   project needs a Claude reviewer.
   - *Revisit when:* a cordoned-mode project has no proved cordoned review
     harness and the owner wants an explicit cross-mode exception, which would
     require its own plan revision.

4. **Cordoned specifier and researcher take `host_open` now.** Chose running
   cordoned specifier and researcher launches on the host's open network
   (`host_open`) without waiting for #3477, keeping their existing launch
   shapes (the specifier has no web tool and gets research only as stored
   artifacts; the researcher sees only the research questions and has search
   as its only tool), over blocking cordoning those roles on #3477 or keeping
   them warded. Because #3477 is held until extra hosts run, and keeping the
   specifier warded caused #4357's concurrent ward handoff failures. The review
   found that the specifier's shell reaches the web under `host_open`, so the
   launch shape doesn't keep it off the web (#1657 withholds only web tools);
   the owner should confirm decision 4 knowing this.
   - *Revisit when:* #3476 and #3477 are reconsidered once extra hosts run, or
     a prompt-injection incident shows the launch shape alone is insufficient
     on `host_open`.

5. **A cordoned reviewer on the writers' host is accepted.** Chose accepting
   the shared-host residual of running a cordoned reviewer on the daemon's
   host beside writers, while keeping fresh context, a read-only checkout,
   instructions from the trusted base, and isolation from its task's writer
   worktree and any writer run's saved session, over keeping reviewers in
   wards or requiring a separate review host. Because this matches the
   shared-host residual the owner already accepted for cordoned verification
   (#3548; revision 137 is the acceptance that stands) and removes ward VM
   memory from review.
   - *Revisit when:* shared-host interference compromises review independence
     in practice.

6. **Newly cordoned roles stay on the daemon's host in this revision.** Chose
   keeping the cordoned specifier, researcher, reviewer, and shadow reviewer
   on the daemon's host for this revision, while stating that placing every
   role on the fleet is later work, over building fleet placement for every
   role immediately or making daemon-host placement a permanent restriction.
   Because separating role cordoning from multi-host placement keeps this
   revision and its implementation units focused while preserving the owner's
   stated direction that every role will eventually run on the fleet.
   - *Revisit when:* daemon-host capacity becomes the bottleneck for
     specification, research, or review, or when fleet placement for those
     roles is scheduled.

## Defaults Chosen at Planning

Each default below was chosen during planning where the owner's decisions left
a detail open; the owner can change any of them before or during review.

- **Every candidate in cordoned mode gets cordoned checks.** That includes an
  adopted hand-back head (code no Freeside run wrote), as a no-image project
  already does, because cordoned mode starts no ward. The operator's explicit
  slot-executor setting for a task remains an explicit setting in projects
  with a project image. A task in ward mode gets ward-mode verification (the
  project image's ward room, and the slot executor for macOS-host commands).
- **A cordoned reviewer runs under `host_open`.** The cordon denies no network
  until #3477, and both reviewers keep their review tools unchanged.
- **A task's mode can only tighten once it is admitted.** A later move to
  ward mode applies from the task's next admission, and a move to cordoned
  mode only to tasks not yet admitted. Over fixing the mode at first
  admission, which would leave the operator racing the specifier's admission
  to put a task in ward mode, and over reading the mode at each admission in
  both directions, which would let a cleared ward setting move untrusted code
  to host checks. A candidate a warded run helped write is always verified in
  ward mode.
- **The per-host cordoned count covers every cordoned launch.** Every role and
  every cordoned check counts against the host's cordoned count, not only
  writers and self-checks.
- **The review floor is stated as a requirement, not a mechanism.** A cordoned
  reviewer runs with fresh context against a checkout it can't write, and
  cannot read its task's writer worktree or any writer run's saved session.
  That read-only checkout isn't built yet; a cordoned review runs only once
  both the class's proof on its host and the adapter build's conformance record
  show the floor, and the implementing unit chooses the mechanism. Under the
  existing cordon layout (`daemon/internal/cordon`), runs on the same task are
  already separated from each other and from the owner's agent configuration
  directory.
- **`history` recipe commands keep today's rule.** The cordoned-check path
  continues to refuse `history` recipe commands until #4003 decides.
- **Mode naming stays distinct from operating mode.** The plan uses the
  owner's words, "cordoned mode" and "ward mode", as a project's execution
  mode, explicitly separate from §5.7's operating modes (`attended_dev` and
  `unattended`).

## Refute-First Findings

An independent refute-first pass and two fresh-context reviews read the
drafts. Each finding is recorded here so it doesn't come back.

- **The store contract under `host_open`: confirmed, fixed.** The draft said
  the cordon enforces the credential-store contract in cordoned mode. Its
  refresh-host and update-host clauses rest on the ward's proxy, and the
  cordon denies no network until #3477. The sentence was restored.
- **The specifier off the web: confirmed, fixed in wording; decision 4
  stands.** The specifier's launch has a shell, and withholding web tools
  (#1657) is still open, so under `host_open` nothing keeps it off the web.
  The plan now says so in §5.4 and §14, and §2's user goal keeps its words,
  since it describes how research reaches the specifier.
- **The reviewer's read-only checkout: confirmed, stated as unbuilt.** The
  built cordon lets a run write its own checkout. The plan states the floor
  as a requirement on the cordoned review launch, shown by the class's proof
  and the adapter's conformance record before a cordoned review runs. The
  isolation half holds as built: each run reopens only its own run
  directory, so no run reads another's checkout or saved session
  (`daemon/internal/cordon/doc.go`, `rules.go`, `config.go`).
- **Reviewer tools: confirmed, fixed.** The draft said both reviewers have
  no web tool, against the open question of provider-side search on review
  launches (#1659). The plan now says their launches don't change.
- **The precedent for the shared-host residual: confirmed, fixed.** #3548 is
  revision 135's walled verifier. Revision 137, which replaced it with host
  checks, is the acceptance the plan cites.
- **Existing projects and Freeside's `history` commands: confirmed, allowed
  by decision 2 with a stated transition.** A project moves to cordoned mode
  only once every cordoned launch it needs has passed conformance, and #4003
  decides Freeside's own move. A project with no project image is never in
  ward mode, rather than always in cordoned mode, so it too keeps running as
  it does today until then, the one exception to no mixing.
- **A task's mode changing mid-task: confirmed, fixed by a default.** A
  task's mode can only tighten once it is admitted, so a cleared ward setting
  can't send a warded writer's candidate to host checks. The first form of
  this default fixed the mode at first admission; the second review found
  that it left the operator racing the specifier's admission to put a task in
  ward mode, where today's per-task setting is read at each writer admission.
- **Smaller fixes, confirmed and fixed:** the slot-executor exception to
  "every recipe command", the verdict class when a slot runs some commands,
  the hold while the daemon's host can't take cordoned work, the shadow
  reviewer's own hold, upkeep wards left unchanged, published text as a
  channel that survives #3477, and two facts in §13 and this note.
- **Upkeep wards in cordoned mode: confirmed, fixed.** "Starts no ward" now
  covers roles and checks; image and build-cache upkeep are unchanged.
- **Commands only the image's room can run: confirmed, fixed.** Such a
  command fails as a cordoned check and blocks publication, so a project
  with one stays in ward mode.
- **"Review launches unchanged": confirmed, fixed.** Today's Claude review
  launch puts its token in the environment, which the cordoned launch rule
  forbids, so the plan keeps the reviewers' tools unchanged, not their
  launches.
- **A stale §11 sentence: confirmed, fixed.** It still said cordoned checks
  were unbuilt and refused.
- **A suite target for another run's directory: plausible, left to a unit.**
  The rules deny it as built, but the conformance suite doesn't appear to
  probe it; the unit that extends the class's proof adds that target.
- **Run isolation for runs of the same task: disproved.** Each launch gets
  its own run directory, and only that directory is reopened.
