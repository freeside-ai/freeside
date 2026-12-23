# AGENTS.md

**Freeside** is an agentic development environment (ADE): a local, durable workflow controller that grants agents the autonomy to turn tasks into evidence-backed pull requests and interrupts a human only when judgment is required. The spec, architecture, and roadmap live in [`docs/plan.md`](docs/plan.md); read it first and argue changes against it. This file holds the conventions that apply to every session: decision notes, branch, PR, and commit discipline, and the monorepo's scope rules.

Freeside is a monorepo. A component directory holds only a `README.md` stating its purpose until the roadmap phase that fills it (`docs/plan.md` §11 and the README name the phase). Do not scaffold a component ahead of its phase. The API schema is provisional (plan §11 Wave 0; decision record in `docs/history/decisions.md`).

CLAUDE.md is a pointer that imports this file; edit AGENTS.md, never the pointer.

<!-- agents-md:managed:devlog -->

## Decision Notes (devlog)

`devlog/` holds selected decision records, not session logs. Most work needs
no note. In the ordinary case, keep at most one note per work unit or PR. Name
it `YYYY-MM-DD-HHMM-slug.md`. Follow the protocol in `devlog/README.md`.

- **Write a note only for a lasting decision or discovery.** A note is
  warranted when the work includes at least one of these:

  - A significant, non-obvious decision that rejects a reasonable option.
  - A finding that materially changes the model, policy, risk, or direction.
  - An owner decision that would otherwise exist only in chat.
  - Essential cross-session context that the issue or PR doesn't carry.
  - A change on the project's mandatory-note list, when it has one.

- **Skip notes for routine work.** Implementation, formatting, ordinary docs,
  dependency updates, mechanical syncs, large mechanical changes such as
  renames, and simple fixes need no note unless they reveal a lasting
  decision or discovery.
- **Find notes from the work first.** Read notes linked from the current issue
  or PR. Otherwise, search by path, topic, contract, or decision name. Read
  the latest note only when resuming the work unit it describes.
- **Treat old notes as evidence, not rules.** Do not silently overturn an
  explicit owner decision. When new evidence conflicts with one, name the old
  decision, explain which assumption or condition changed, and propose the
  revision.

<!-- /agents-md:managed:devlog -->

## Agent Setup

Agent-setup profile: High-assurance. A decision note is mandatory for:

- contract and safety-policy changes;
- material plan, architecture, or ADR decisions;
- Tier A work, as Assurance Tiers classifies it;
- adversarial audits whose findings change policy or implementation;
- explicit owner choices that would otherwise exist only in chat.

Tier B and C work needs a note only under an ordinary decision-note trigger.
Routine implementation and coordination need no note. GitHub issues and git
are the only sources of active work state; a note records why, never status.

### Coordination model

- **Current shape:** Shapes 2 and 3 on the landing baseline:
  path-and-dependency units with forge-visible claims, and typed relations
  for start order (`starts-after`), merge order (`merges-after`), and
  stacking (`stacked-on`), with no mutual exclusion. Authorized units start
  in isolated checkouts unless a recorded `starts-after` says otherwise, and
  the `required` check on the landing tip validates every merge
  (Coordination). No fixed width: open units are bounded by each wave
  tracker, live claims, and review bandwidth.
- **Evidence basis:** Waves 3–6 show recurring parallel fronts; PR #801
  established typed relations; Wave 6 tracker #835 identifies review bandwidth
  as the constraint. After Wave 8's seven-link chain serialized units with no
  recorded code dependence, owner decision #1709 (2026-10-02) limited contract
  serialization to assessed conflicts under a cap of two. The parallel-work
  proposal (freeasinbird/free-skills#291) found that start-time checks held
  back safe work yet let untested combinations reach `main`, and the owner
  adopted its rules on 2026-10-14
  (`devlog/2026-10-26-1505-start-freely-validate-at-landing.md`).
- **Detailed mechanics:** [`docs/coordination.md`](docs/coordination.md).
- **Reassess when:** After the first wave under these rules, read the four
  measures (how often a PR fails at landing and why, how often a rebase
  conflicts and in which files, how long a PR waits to land, and how much
  work is discarded because a dependency was missed) and reassess when any
  of them shows the rules costing more than the serialization they replaced.

## Work-Unit Stages

Freeside's work-unit stages are planning and implementation. Review
convergence, the human merge gate, and post-merge cleanup stay phases of the
finish-line workflow, not stages. A stage adds no authorization door and
weakens none of the claim, relationship, review, or merge gates in this file.

### Planning

- **Activation:** Explicit owner fiat in the form `Plan #N`. A bare issue,
  label, claim, existing plan, or satisfied dependency does not activate it.
- **Allowed mutations:** Only these, and only under a planning reservation
  that is unexpired with enough margin left for the write and its post-write
  verification (`docs/coordination.md` §Stages): the assigned issue's body,
  as the authoritative work contract; the issue's one versioned
  planning-reservation comment, replaced in place by the current
  implementation-plan comment or an explicit release marker; an edit or
  explicit non-current marker on a superseded plan comment; and trackers
  whose projections derive from an edited Dependencies field. Expiry ends
  planning-write authority; continue only with a fresh reservation obtained
  through that document's recovery procedure. A mutation whose verification
  finishes after expiry stays visible but unverified and never satisfies the
  planning finish line; the only write allowed then is the recovery-only
  partial-state report that procedure requires, which is neither planning
  output nor authority to continue. While active, the reservation blocks
  implementation of its own issue and no other unit; it is not a claim or an
  authorization door. No claim,
  branch, PR, code, or implementation change is allowed.
- **Required input:** The assigned issue and freshly resolved default-branch
  state; when changing Dependencies, the complete containing-tracker discovery
  and current projection inputs that `docs/coordination.md` requires. Apply
  Forge Edits below; an enforced writer lock or atomic transaction is not a
  planning precondition.
- **Durable output:** The completed issue-body contract and one current
  implementation-plan comment.
- **Finish line:** Both outputs verified on the forge, with no claim or
  implementation started.
- **Transition:** Owner fiat hands the unit to implementation with `Handle #N,
  implementation plan in comments`; an already scheduled issue may instead
  enter implementation through the existing pickup door. A completed plan
  never authorizes implementation by itself.

### Implementation

- **Activation:** Explicit owner fiat in the form `Handle #N` for an
  issue-backed unit, a direct session-contained owner assignment with no
  issue, or pickup through the project's explicitly authorized scheduling
  door. When planning
  ran first, the input includes the plan in comments.
- **Allowed mutations:** The ordinary work-unit surface: its claim, isolated
  branch or worktree, declared paths, implementation and verification
  artifacts, review responses, and PR.
- **Required input:** The authoritative issue contract or, for a direct
  session-contained assignment, its prompt-backed work contract; when a
  planning stage ran, its single current implementation-plan comment. Execute
  that plan instead of replanning unless it conflicts with the work contract,
  this project's policy, dependencies, or current code reality; then the
  authoritative source wins and you surface the mismatch.
- **Durable output:** An open, evidence-backed PR carrying the implementation
  and its verification record.
- **Finish line:** The Default Agent Finish Line in this file: an open,
  review-ready PR with required checks green.
- **Transition:** A human decides whether to merge; after a verified merge,
  post-merge cleanup follows the record below.

## Merge Cleanup

### Post-merge obligations

- **Containing trackers:** For an issue-backed merged unit, find every open
  tracker (wave, feature, or backlog) that lists its verified closing issue.
  A closed tracker, including a completed wave's, is never mutated. Zero open
  containing trackers is a valid zero-work result, not an
  incomplete-reconciliation error. A direct, session-contained unit has no
  containing tracker.
- **Refresh:** In each containing tracker, as one edit, apply the refresh in
  `docs/tracker-format.md` (§refresh) with Freeside's **Startable now** rule
  from `docs/coordination.md` (Tracking Issues). The tracker carries start
  order only; there is no **Mergeable next** to recompute.
- **Detailed mechanics:** `docs/coordination.md`.
- **Report:** Name newly unblocked units without claiming or starting them.
  The required check reruns on each open PR when it is next brought up to
  date, so the report names no invalidated integration evidence.

<!-- agents-md:managed:finish-line -->

## Default Agent Finish Line

For changes to code, docs, assets, or project state, finish with an open,
review-ready PR and green required checks. Leave the PR unmerged. Merge only
when the user asks or the project has an explicit self-merge policy.

Before implementation, define a small work contract:

- Objective.
- Testable acceptance criteria.
- Scope.
- Dependencies and blockers.
- Explicit non-goals.

A direct user request needs no issue. The request and PR carry its contract.
Use a tracker issue when the work must:

- Continue in a later session.
- Pass between agents or sessions, even during one short session.
- Coordinate concurrent workers.
- Enter a backlog.

When one agent or session hands work to another, use the issue and its
comments. Put there what the next one needs and what the previous one produced,
not only chat. Before handoff, create an issue for actionable work deferred
beyond the current scope.

A project may define optional work-unit stages in a project-specific section
outside the managed blocks. An active stage controls what may change and where
to stop:

- An implementation stage runs only its allowed checklist steps and stops
  where the active stage says to stop.
- A non-implementation stage follows its own record.
- Finishing one stage hands work off. It doesn't authorize the next stage.
- Work outside a declared stage runs the full checklist, except actions owned
  by another declared stage.

Start work only from an explicit user assignment. An issue, label, backlog
entry, satisfied dependency, completed plan, or claim isn't authorization.
An agent may choose work for itself only when an explicit project policy
allows it.

The implementation checklist:

1. Read the README. When resuming work, also read its issue or PR and linked
   decision notes. Resolve the default branch and update it from its remote.
   Start from that exact tip. Only a declared stacked PR may start elsewhere;
   see Branches.
2. Create a correctly named branch in a dedicated worktree or equivalent
   isolated checkout. See Branches for the primary-checkout exception.
3. Make the scoped change. For a visible UI change, capture the current state
   before you change it. Include the docs, tests, and assets needed to keep
   the change complete. Add a decision note only when its triggers apply.
   Write scratch scripts and temporary output outside the checkout, in a
   session workspace or temporary directory.
4. Run relevant verification and the standard lint, build, and test checks.
   Record any check you could not run in the PR.
5. Commit one concern at a time. Explain why in each commit body.
6. Push and open the PR with the template. Remove sections that don't apply.
7. Follow "Handing Off the PR" under Pull Requests. Leave the PR open for a
   human to review and merge.

Before committing work on a destructive path, credential-leak surface, or
returned-object trust boundary, read `docs/agent-workflow.md` §refute-first and
run its verification pass. A destructive path includes delete or cleanup. A
returned-object trust boundary is where code trusts fields returned by an
external call or deserializer. This extra pass doesn't apply to a docs typo or
unrelated refactor.

<!-- /agents-md:managed:finish-line -->

<!-- agents-md:managed:context -->

## Context Discipline

Working context is limited. Content added now is sent again with later tool
calls, so early noise makes every later step more expensive. Keep durable
state in files, such as the issue, PR body, or decision note. Keep only what
the current step needs in working context.

- **Keep raw bulk out.** Prefer a relevant file section, match list, or
  filtered log tail over a whole file or unfiltered output.
- **Delegate broad reading when supported.** Use a delegate for large searches
  or mechanical sweeps only when the platform and session permit it. Ask for
  conclusions, `file:line` references, and a short summary, never raw output.
- **Use bounded reads when delegation is unavailable.** A few targeted reads
  are also better than a delegate for a small question.
- **Match the delegate to the task.** When you can choose a model or effort
  level, use the cheapest capable option for mechanical reading. Skip this when
  the platform offers neither choice.
- **Explain large parallel work first.** One delegate for exploration or
  review is normal. Before using more, state the expected scale and get the
  user's approval or stay within a budget they already set.
- **Suggest a fresh session at a natural boundary.** After a PR handoff,
  review round, or work unit, a long session adds little value. Suggest a new
  session seeded with the PR number. The PR and decision note carry the state.

<!-- /agents-md:managed:context -->

<!-- agents-md:managed:communication -->

## Writing for Humans

People scan human-facing work such as handoffs, PRs, issues, plans, reviews,
and questions. Make the important point clear without requiring them to
translate agent jargon or search for the conclusion.

- **Lead with the bottom line.** Start with the conclusion, decision, or ask.
  Include any assumption or caveat that could change it. Put support below in
  order of importance.
- **Front-load each unit.** Begin every heading, bullet, and paragraph with
  its key words.
- **Layer detail.** Keep the decision in the skim layer. Put evidence,
  options, and detail below it or in a linked issue or note. Do not remove
  needed evidence just to make the text shorter.
- **Ask about three questions per round.** Start with questions that block the
  work. Give each a recommended answer and one-line reason. Turn questions
  with a safe default into visible assumptions the reader can reject. Save
  remaining blocking questions for the next round.
- **Reserve flags for meaningful risk.** Label severity when useful. Flag
  facts that change the decision or confidence in the result. Make rare,
  critical warnings easy to notice.
- **State uncertainty plainly.** Say what was not verified and what remains
  uncertain. Clear writing must not make weak evidence look conclusive.

<!-- /agents-md:managed:communication -->

## Build, Test, Run

Run standard checks from the repo root with
`bash scripts/check.sh <component> [step...]`; `--list` lists components and
steps, and `daemon test -- <go test argument>...` runs selected daemon
packages. Its step table is authoritative. Read its header for tool overrides
and opt-in live suites. CI uses the same script except daemon lint, which
uses golangci-lint-action at the same pinned version.
`.github/workflows/pull-request.yml` has no path filter: it calls reusable
workflows for changed components and reports `required`. Branch protection
requires that check and an up-to-date branch. Leave a PR behind `main`, before
handoff and after it: the lander (`land-approved-prs`) refreshes it when it
selects the PR. Before handoff, refresh it onto `main` yourself only when the
merge-result audit finds a conflict or a landed change needs a fix in it
(Integration Ordering and Merge-Result Audit). After handoff, refresh it only
when the lander hands it back (`needs-rework`) or the owner asks
(`docs/agent-workflow.md` §handing-off step 3).

Operator
tools that are not checks live with their component: installers in
app/README.md, image builds in images/README.md, the real unattended run in
daemon/README.md (Run The Installed Daemon From Its Settings), the attended
run of an unreleased build in daemon/README.md (Run An Unreleased Build
With The Deputy), and the API linter pin in api/README.md. `prompts/` and
`policy/` are not yet initialized. Lint, format, and CI follow the
daemon's pattern, `daemon/.golangci.yml` and
`.github/workflows/daemon-ci.yml` (Linux runs build, test, vet, and lint;
macOS runs build and test); each new component adds its own on that pattern
in its first PR, registers its steps in `scripts/check.sh`, and registers
its paths in `pull-request.yml`.

Before inspecting daemon state or waiting for a change, read
`daemon/README.md` (Read A Task's Record), including its stopped-root recipe
requirements. For a running daemon, use `freesided inspect` instead of
database queries or logs.
Start a development daemon with `bash scripts/dev-instance.sh --daemon-only`;
it prints `root=<root>`, with the database at `<root>/daemon/freeside.db`.

While iterating on a visible `app/` change, render only the surfaces the step
touches with `bash app/scripts/render-surfaces.sh OUTPUT_DIR SURFACE...` and
run only the affected test suites. At the end, record screenshot digests per
render-changing commit, then run the full `app` test step once before push.
The full screenshot matrix takes minutes; a selected render takes seconds.
Detail: `app/README.md` (Iterating on a Visible Change).

While iterating on a `daemon/` change, run only the packages the step touches
with `bash scripts/check.sh daemon test -- ./internal/<package>/...`, not a
bare `go test`, which skips the run limit, git change, and decoy and may not
reuse their cached results. Run the full `bash scripts/check.sh daemon` once
before push. Detail: `daemon/README.md` (Local Test Runs on a Shared Machine).

Before measuring or optimizing performance at any layer, read
`docs/performance.md` for the measures, integrity guards, existing tools,
noise discipline, and Freeside-specific measurement traps.

## Code Comments

Write no code comments or docstrings, in any language. A comment can't be
enforced, costs context on every read, and can excuse a shortcut. At
`78ba59f53`, comments were 32% of the bytes of the daemon's production Go,
and their share of lines was rising. Decision record:
`devlog/2026-12-04-0839-no-code-comments.md`.

- **Survivors:** directives a tool reads (build constraints, `//go:`
  directives, `nolint` and `#nosec` lines with their explanations, cgo
  preambles, generated-file markers, the SQL `-- drop:` line, shebangs), a
  package doc in `doc.go`, and a shell script's file header.
- **Where the content goes:** by default, nowhere (delete the comment), or
  into a clarifying helper or constant name, or into the package's `doc.go`.
  Write a new test only when the comment states a rule a Tier A gate
  enforces. History and issue numbers go in the commit body; unfinished work
  goes in an issue.
- **Existing comments:** delete or convert a comment when you change the
  code it describes. Leave the rest to the drain units on #4031.
- **A false claim is a finding.** When a comment claims what the code
  doesn't do, file an issue; don't write a test that passes around it.
- **Enforcement is this instruction alone.** No hook or check fails on a
  comment. Re-running the strip tool clears comments that come back.
- **Tools:** for Go, run from `daemon/`. They stay for re-draining: run
  them on a file whose comments came back.
  `go run ./cmd/freeside-comment-strip <file>...` removes every comment
  but the survivors from the named Go files.
  `go run ./cmd/freeside-comment-proof [--allow-package-doc] <base> <head> <path>...`
  proves that the change between two revisions touched nothing but
  comments; `--allow-package-doc` also allows prose edits in a `doc.go`
  file's package doc while keeping every code-token and tool-directive
  check intact. A comment-drain or comment-strip unit proves with the
  default command without `--allow-package-doc`, so a lost `doc.go`
  package doc still fails. Detail: `daemon/internal/gocomment/doc.go`. For
  Swift, run from the repository root.
  `swift run --package-path app/CommentTools freeside-swift-comment-strip <file>...`
  and
  `swift run --package-path app/CommentTools freeside-swift-comment-proof <base> <head> <path>...`
  do the same for the app's Swift files; the strip doesn't format, so
  run swift-format before the proof. Detail: `app/CommentTools/README.md`.
- **Size check:** a `doc.go` past roughly 150 lines prompts the reviewer
  to ask what in it belongs in a name or, for a rule a Tier A gate
  enforces, a test. It is a review prompt, not a limit. Decision record:
  `devlog/2026-12-06-0823-comment-drain-closeout.md`.

## Daemon Coding Conventions

Binding for new and changed `daemon/` Go code; the detail lives at point of
use, not here. The rules are a ratchet, not a retroactive claim: a deviation
that predates these conventions gets a tracker issue and drains as its own
unit, never a fix in passing (Monorepo Scope Discipline).

- **Enums:** a named string type with a `valid()` predicate and an `AllX`
  slice as the single registration point; the zero value `""` is invalid by
  design. Detail: `daemon/internal/domain/doc.go`.
- **Switches over enums:** a validity `valid()` switch uses `default` because
  it is a predicate. A switch that dispatches behaviour omits `default`, so
  the `exhaustive` linter (`default-signifies-exhaustive: true` in
  `daemon/.golangci.yml`) forces a new member to be handled, with a trailing
  fallback return for the invalid zero value.
- **Golden tests:** `json.MarshalIndent` of a fixed, valid fixture: UTC-fixed
  times, pointer-for-optional rendering explicit null, and no map fields in
  the contract shapes goldens pin (a package-private persistence format is
  not one). Fixtures double as validation-positive cases. Worked example:
  `daemon/README.md`; shared helper: `daemon/internal/golden`.
- **New tables:** a table a migration creates stores each fact once, in
  plain columns, with no JSON body that repeats them. A content-addressed
  record keeps its body, and its lookup columns are derived from it, never
  copied by hand. Detail: `daemon/README.md` (Adding a Migration); decision
  record: `devlog/2026-11-25-2231-store-once-new-tables.md`.
- **Trust boundaries at reconstruction/persistence:** this covers stored
  authority bits only. A boundary that decodes a row or accepts an exported
  struct carrying a bit that grants authority (`publish_eligible`, recipe
  approval, a provenance head) re-runs the trusted policy gate against
  current state (for example the approved-recipe set). The decoded or
  caller-supplied bit is never trusted, and the re-gate fails closed. The
  re-gate guards against a bit gone stale under current policy, not against
  tampering with the daemon's own database (Assurance Tiers, Tiers, has the
  Tier A ratchet on tests and checks for that). Other rows decode with plain
  validation (Tier B) or skip and log a bad row (Tier C); see Assurance
  Tiers. Detail: `daemon/internal/store/artifact_boundary_test.go`.
- **Timer-dependent tests:** a test whose behavior depends on real stdlib
  time in the code under test (`time.Timer`, `time.Ticker`, `time.After`, a
  `context` deadline) runs inside a `testing/synctest` bubble, not a
  real-clock sleep or poll. This is a ratchet on new or substantially revised
  tests, not a retrofit sweep, and applies only where the code uses the real
  `time` package; injected-clock behavior (the scheduler's occurrence-due
  logic, the janitor and engine `now`) is already deterministic. Detail:
  `daemon/README.md`; worked example:
  `daemon/internal/scheduler/run_synctest_test.go`.
- **Executed test fixtures:** a test that writes a file it then executes,
  directly or through `PATH`, writes it with `execfixture.Write`, so a
  parallel fork can't make the exec fail with `text file busy`. Fixtures
  nothing executes stay as they are; this is a ratchet, not a sweep.
  Detail: `daemon/internal/execfixture/doc.go`.
- **Fixture git environments:** a test helper that runs git starting from
  the process environment builds it from `gitenv.Scrubbed()` and appends its
  pins, so an inherited `GIT_DIR` never retargets it at the developer's
  repository. `scripts/check.sh daemon test` fails when a helper that skips
  it writes through an inherited `GIT_DIR`. Detail:
  `daemon/internal/gitenv/doc.go`.
- **Test shapes:** a new or substantially revised test takes none of the
  seven shapes the 2026-11-16 audit found: a test per add-only migration, a
  store test that migrates from empty, a reopen or kill test per record
  type, a data-rewrite migration test that outlives the squash, one refusal
  asserted at several layers, a test of a test double beyond the shared
  contract suite, and a kill matrix or enum loop with more rows than
  distinct states. Each rule has stated exceptions; a Tier A gate keeps its
  tests at its own layer. This is a ratchet, not a sweep. Detail:
  `daemon/README.md` (Testing conventions); decision record:
  `devlog/2026-11-16-2122-test-writing-rules.md`.
- **Adding a test:** a new non-gate test must justify a realistic production
  failure mode that no existing test catches; adding, removing, or changing a
  Tier A gate test stays Tier A work (Assurance Tiers, Classification).
  `scripts/check.sh scripts test-guards` enforces the five test-growth limits
  against `scripts/test-guards-baseline.json`. Detail: `daemon/README.md`
  (Testing conventions).
- **Removing a test:** only removing, disabling, or changing a Tier A gate
  test needs a stated reason, and that stays Tier A work (Assurance Tiers,
  Classification). Other tests go without ceremony. Detail: `daemon/README.md`
  (Testing conventions).

## Assurance Tiers

The full assurance process applies only where authority is granted or
untrusted input enters. Everything upstream of those gates gets ordinary
engineering. Decision record: `devlog/2026-11-03-1442-assurance-tiers.md`.

- **"Returned-object trust boundary" means Tier A work only.** That holds
  wherever this project uses the term: the refute-first trigger (Default
  Agent Finish Line), pre-push risk (Pull Requests and
  `docs/agent-workflow.md` §pre-push-review), and the mandatory-note list
  (Agent Setup). Tier B and C work is not a returned-object trust boundary,
  even when it decodes a row. The rule lives here because the managed
  blocks and `docs/agent-workflow.md` are refreshed from the agent-setup
  template.

### Threat Model

- **Trusted:** the daemon's own database, artifact store, and binary.
  Anything that can write them can replace the daemon.
- **Untrusted:** agent output and workspaces, GitHub and provider API
  responses, client requests, CI results, research fetches, and
  repository-supplied config.

### Tiers

- **Tier A, authority and untrusted input.** Credential storage and
  injection, GitHub publish, approvals and decision binding, import and
  handoff, verification verdicts and recipe approval, ward egress and
  runner capabilities, destructive cleanup, and migrations that rewrite
  data. Keeps the full bar: refute-first, a fresh-context review, a
  mandatory note, a re-check of stored authority against current policy on
  read (a staleness guard, kept wherever a stored bit grants authority),
  and tamper tests where the input is untrusted.
  Tier A store code trusts the daemon's own tables, so it adds no test
  that edits them with raw SQL to simulate tampering, and no
  column-versus-body cross-check, which compares a stored column with the
  same fact in that row's own body, even when the column names another
  record. A unit that changes a row's decode, or what that row's tests
  assert, removes that row's existing ones; no unit opens a file only to
  drain it. These stay, and so do their tests, even when raw SQL sets the
  test up:
  - A re-check of stored authority against current policy.
  - A check of untrusted input, with its tamper tests.
  - A check that rebuilds an id or digest, follows a chain, or binds one
    record to another, with its existing tests.
  - A trigger, CHECK, or unique constraint that refuses a write, which
    guards against the daemon's own bugs.

  For any other raw-SQL test, ask whether the daemon could have left the row
  in that state itself: in ordinary running, under an older policy, under an
  older or newer build, or because another record changed since. If so, the
  test stays, as `TestTrustProfileStaleEncodingRowFailsClosed`, a staleness
  test, does. If only an edit from outside the daemon could, it simulates
  tampering. Removing a gate test under this ratchet is still Tier A work,
  with the ratchet as its stated reason. Decision record:
  `devlog/2026-12-22-1407-tier-a-trusted-database-ratchet.md`.
- **Tier B, ordinary state.** Task lines, routing, pools and holds, the
  quota park, schedules, timelines, sync projections, and operator
  commands. Validate on write and test the behavior. Rows decode with
  plain validation, and a bad row is a bug that fails loudly. No
  column-versus-body cross-checks, no tamper tests, and a note only when
  an ordinary decision-note trigger applies.
  A unit that changes a Tier B row's decode or its tests removes that
  row's existing column-versus-body cross-checks and tamper cases
  instead of extending or reshaping them, unless a Tier A gate relies on
  them; trace the read's Tier A callers first. Adding, removing, or
  changing a tamper test of a Tier A gate stays Tier A work
  (Classification), and the Tier A ratchet above decides whether a Tier A
  row's test goes. A Tier B row's check that stays for a Tier A gate keeps
  its tests. Decision record:
  `devlog/2026-11-07-1119-tier-b-tamper-ratchet.md`.
- **Tier C, advisory.** Usage readings shown to the operator,
  comprehension events, and metrics. Best effort: skip and log a bad row
  rather than fail a whole listing.

### Classification

- **By path.** A change that touches any Tier A path below is Tier A, even
  when most of it is Tier B, apart from the test-only files the next rule
  names and the proven comment-only changes below. A new Tier A gate has a
  test named for what it re-checks, so a reviewer can see a path that
  skips it.
  `scripts/tier-a-lookup.sh <path>...` (or `--range <base> <head>`)
  reports which entry, if any, lists a path.
- **Test-only files don't make a change Tier A by path.** A `_test.go`
  file or a file under a `testdata/` directory doesn't make a change Tier
  A by its path, because Go's ordinary build leaves both out; the rest of
  the change is classified on its own, and the next rule names the test
  changes that stay Tier A. So a change limited to such files in a Tier A
  path is Tier B, and so is one whose only other file is
  `daemon/.golangci.yml`, which isn't on the Tier A list, as in #2706,
  #2709, and #2711. Any other Go file keeps its path's tier even when only
  tests use it, because Go compiles it into its package; a name with
  "test" in it is no evidence (`internal/signet/test_notice.go` is
  production code). Edits that leave every assertion and every credential
  use as they were, such as adding `t.Parallel()` or `t.TempDir()` or
  extracting a helper inside a `_test.go` file, are Tier B. Decision
  record: `devlog/2026-11-06-0930-test-only-tier-b.md`.
- **Gate tests and live credentials keep the Tier A bar.** Two test
  changes stay Tier A wherever they sit:
  - Adding or removing a test that checks a Tier A gate (a refusal,
    tamper, or re-gate test), or changing what such a test asserts.
    Disabling one counts as removing it, whether by `t.Skip`, a build
    constraint, or a `TestMain` that never runs it. Changing what it
    asserts includes editing a golden or other `testdata/` file it
    compares against, or a `_test.go` helper, fixture, or `init` that
    changes what it feeds the gate or checks.
  - Changing how a test reads, uses, or prints a real credential, or what
    it writes to a real external service, as the opt-in live suites
    (`*_live_test.go`) do.
- **A proven comment-only change is Tier B.** A change to a Tier A path is
  Tier B when `freeside-comment-proof` or
  `freeside-comment-proof --allow-package-doc` (Code Comments) passes on
  that path's files: the code with comments skipped and the kept
  directives are unchanged (with `--allow-package-doc` permitting prose
  edits in a `doc.go` package doc while still checking every token and
  directive inside it), so the change grants and screens nothing new. Such
  a change to a shared package isn't a `kind:contract` unit (Contract
  Changes). A proof that fails or didn't run leaves the change at its
  path's tier. Record the proof's command and output in the PR's
  Verification. Decision records:
  `devlog/2026-12-04-0839-no-code-comments.md` and
  `devlog/2026-12-07-0538-doc-go-proof-tier-b.md`.
- **An unlisted file joins the list.** Work in a file the list misses is
  still Tier A when it does what a Tier A category names (grants
  authority, stores or injects a credential, deletes real state, rewrites
  data, or lets untrusted input reach any of these). That PR adds the file
  to the list.
- **Untrusted input that grants nothing.** Untrusted input is Tier A where
  it can grant authority, reach a credential, or change what gets
  published, imported, or verified. Where it only feeds scheduling or
  display, validate it where it enters, under Tier B or C.
- **Client authority is Tier A.** The paired-device bearer check, pairing
  codes, and client enrollment grant a client authority over the daemon,
  so they count as approvals and decision binding. Operator commands that
  arrive through that check stay Tier B.

### Tier A Paths

`scripts/check-tier-a-paths.sh`, which the `required` check runs on every
pull request, fails when an entry matches nothing. An entry is a
backticked path in a bullet; a bare file name resolves against the
directory named before it in the same bullet, and that directory then
lists only the names resolved against it. Entries are relative to
`daemon/`, so one outside it starts with `../`:

- **Runner containment, egress, and credential volumes:**
  `internal/ward/`, `internal/wardstore/`, `internal/buildproxy/`,
  `internal/daemonshell/tailscale_cli.go` (chooses the only Tailscale CLI
  the daemon starts, and refuses one a cordoned run on its host could
  replace), `internal/daemonshell/tailscaled_socket.go` and
  `internal/daemonshell/peer_uid.go`, `internal/daemonshell/peer_uid_darwin.go`,
  and `internal/daemonshell/peer_uid_linux.go` (ask tailscaled for the
  listen addresses only when its socket's peer and file are both root, so
  a cordoned run can't answer in its place),
  `internal/projectimage/apple.go` (the host-side image provenance and
  allowlist gates), `internal/projectimage/oci_evidence.go` (decodes
  and verifies the untrusted image archive),
  `internal/projectimage/registry_retire.go` (decides whether a retained
  registry may be deleted, and deletes it),
  `internal/projectimage/registry_builds.go` (the record of who built on a
  port, which that decision reads), and
  `internal/projectimage/builder_vm.go` (stops the image builder and
  force-deletes the containers a build's reservation label marks),
  `internal/engine/project_image_build_gate.go` (its exclusive hold guards
  destructive build recovery and registry re-proofs against concurrent
  builds), `internal/engine/daemon_memory.go` (its `ListLeft`,
  `ListReleasable`, and `held` set decide which reservation ids reach
  `RecoverBuild` and the operator release),
  `internal/daemoncompose/daemon_memory.go` (wires `RecoverBuild`
  into start recovery and sweeps left daemon reservations),
  `internal/daemoncompose/daemon_memory_release.go` (admits only open
  releasable daemon reservations to the operator release and dispatches
  each kind's proof), `cmd/freesided/release_daemon_memory.go` (parses
  the operator release flags without a force flag and forwards only to
  the running daemon's release hook),
  `internal/cordon/` (the cordoned writer's rule file, its launch, the
  setup token it hands the CLI on its own descriptor, the Codex launch's
  rule file that keeps the access snapshot from every process, the relay
  that adds its token to the CLI's model requests, the tool closure and
  stand-in probes that gate it, the run-end proof
  that kills every process in the launch's sandbox, the export that reads
  the worktree once that proof has passed, the conformance suite whose
  recorded pass declares the class, the supervisor and restart
  recovery that decide which process is signaled, which run is exported
  or ended lost, and which run's directory is removed, and the
  configuration builder and flags the configuration comes from),
  `internal/daemoncompose/cordon_backend.go` (composes the daemon host's
  cordon backend and chooses which proof it declares from),
  `internal/daemoncompose/cordon_proofs.go` (runs each host's suite, binds
  each record to the host whose suite wrote it, and sets the host's proof
  condition),
  `internal/domain/cordon_adoption.go` and
  `internal/store/cordon_adoption.go` (an automatic CLI update's record and
  its allowed moves, the accepted version floor, and the owner policy
  resolved from the settings revisions on every read),
  `internal/daemoncompose/cordon_adoption.go` (decides when a vendor's
  newer CLI build replaces a pin with no person behind it, re-checks the
  policy, build, and proof as it saves the pin, and goes back to the earlier
  one), `internal/daemoncompose/cordon_candidate.go` (proves such a build
  apart from the live proofs, and confirms the saved one after a restart),
  `internal/daemoncompose/cordon_gate.go` (reads the setup token or Codex
  access-only snapshot a cordoned launch runs with for the admission's own
  generation, refuses Codex writers on non-daemon hosts, decides when a
  launch requires the class's proof, keeps a shutdown from canceling a
  run, and screens a failed run's transcript before it is kept), `internal/cordonhost/` (the host launcher and its client: the
  protocol that carries a launch's token and its end report, the install
  check that refuses to serve from an install the run account could
  change, the seed it stages, the conformance records that cross back
  to the daemon, and the probe, stand-in, disclaim, supervise, serve, and
  holds verbs the launcher runs),
  `internal/daemoncompose/execution_hosts.go` (makes the daemon's SSH key,
  writes each named host's known-hosts file from its pinned key, and
  builds the forward and the gate that carry a launch's token to that
  host), `internal/daemoncompose/host_lost.go` (refuses a lost host's
  launches, and decides from the host's report when it may have launches
  again), `cmd/freesided/execution_host.go` (scans and pins the host key
  that forward trusts, and prints the daemon's public key), and
  `cmd/freeside-launcher-build/` (computes the launcher build hash that
  decides which host launchers the daemon treats as its own build).
- **Rig cleanup namespace:** `internal/wardname/` (the one definition of
  the runtime names rig cleanup and stale recovery may act on),
  `internal/daemonlock/rig.go` (admits a bound name only through those
  patterns), `cmd/freesided/rig.go` (deletes the recorded containers
  and lineup probe networks a stale or held rig left, and decides which
  remaining names reach a review journal), and
  `cmd/freesided/project_image_registry.go` (reads each listed database for
  references and runs the retirement).
- **Image scratch cleanup:**
  `internal/daemoncompose/image_scratch_sweep.go` (deletes leftover per-pass
  project-image rebuild and image-upkeep scratch directories under the seed
  root, and decides which entries match the name prefix, are real
  directories, and sit inside the seed root).
- **Ward scratch cleanup:** `internal/daemoncompose/ward_scratch.go`
  (chooses the ward scratch parent under the state directory whose leftover
  entries the ward's start-up sweep deletes, and runs that sweep).
- **Credential injection, admission, and runner capabilities:**
  `internal/runnerio/` (the setup token type and the instruction composer),
  `internal/acp/` (decides which of an Antigravity session's calls run, and
  which turns its result reports as completed),
  `internal/engine/agent_admission.go` (choosing an agent chooses which
  credential runs), `internal/engine/codex_writer_admission.go` (admits a
  Codex writer only as the implementer, on the daemon host, the pinned
  adapter, a ChatGPT subscription login, and the cordon),
  `internal/agentbaseline/codex_writer_pin.go` (the adapter and route that
  join compares against), `internal/engine/admission.go` (the
  runner capability floor), `internal/engine/specification_egress.go`
  (decides which egress a recorded specification or discussion admission
  may start under, for its runner class), `internal/engine/ward_retirement.go`
  (refuses a launch that resolves to a retired class, a stored admission
  that never started among them, and a verification bound to a project
  image), `internal/domain/capability.go`,
  `internal/domain/execution.go` (`RequiredCapabilities`, the per-class
  unattended minimum), `internal/domain/conformance.go`
  (`ProvableCapabilities`, the class ceiling the store refuses over-claims
  against), `internal/store/conformance.go` (whether a backend's durable
  proof lets it run unattended), `internal/store/execution.go` (the
  admission write, which re-checks an admission's agent binding against
  the enrollment generation whose credential it runs on),
  `internal/macverify/` (the host
  verification executor's backend and its declaration),
  `internal/engine/host_verification_admission.go` (admits a verification
  job onto the host executor and never a ward role),
  `internal/engine/candidate_writers.go` (the rule that picks, from the
  runs that wrote a candidate, which room verifies each of its commands),
  `internal/engine/cordoned_check_admission.go` (admits a verification to
  run its commands as cordoned checks, on the class's floor and its
  host's proof), `internal/engine/uncordoned_check_admission.go` (admits an
  uncordoned candidate's verification to run its commands as checks of that
  class, on a host that isn't the daemon's, while the project's settings
  allow it), `internal/engine/cordoned_check_room.go` (maps a check's
  end to its step's result and releases a check's place only on a proven
  end), `internal/engine/host_check.go` (admits an operator's host check, on
  the same floor and proof, and releases its place only on a proven end),
  `internal/daemoncompose/host_check.go` (decides which project's
  default-branch recipe a host check may run, and deletes the trees it
  wrote), `cmd/freesided/check_host.go` (the operator command that asks for
  one over the running daemon's control socket),
  `internal/store/cordoned_check.go` (re-checks the host's durable
  proof before an unattended check is admitted),
  `internal/domain/review_admission.go` and
  `internal/store/review_admissions.go` (the review admission record and
  the runner class and host it binds a review to),
  `internal/engine/review_admission.go` (admits a reviewer's agent under
  the class its task resolves to, and refuses a cordoned review whose
  adapter has no covering row for the review launch),
  `internal/engine/cordoned_review_admission.go` (resolves a review's class
  from the project and the task, and checks the daemon host's cordon
  against the class's floor before a cordoned review is admitted),
  `internal/store/cordoned_review.go` (re-checks the host's durable proof
  and the cordoned place count before a cordoned review is admitted),
  `internal/daemoncompose/cordoned_mode_move.go` (decides when a project's
  cordoned launches and default-branch tip recipe are proved and records its
  move to cordoned mode, after which no role or check of its cordoned-mode
  tasks runs in a ward), `internal/domain/cordoned_mode.go` and
  `internal/store/cordoned_mode.go` (the move's record, which a later
  write never undoes),
  `internal/daemoncompose/cordon_review.go` (sends each review to the
  source its admitted class names, hands a cordoned review the setup token
  of its admission's generation on the daemon host's cordon, and reads its
  transcript and outcome),
  `internal/daemoncompose/cordon_antigravity_writer.go` (holds an
  Antigravity writer's launch, export, and recovery to the admission it
  names on this host),
  `internal/daemoncompose/cordon_codex_review.go` (hands a cordoned Codex
  review the access-only credential of the reviewer line's identity on the
  daemon host's cordon, and reads its transcript and outcome),
  `internal/daemoncompose/native_codex_review.go` (decides when the Codex
  reviewer is the cordoned launch and nothing else, computes the
  configuration digest its approval names, and holds an automatic CLI
  update until that approval covers the new build),
  `internal/exec/claude/review_conformance.go` (judges, from a proof run's
  transcript, which capabilities the cordoned review launch proved),
  `internal/exec/codex/` (cordoned Codex review and writer arguments, the
  Codex writer stage provider and transcript completion gate, their proof
  launches and judges whose verdicts decide which capabilities their rows
  prove, and the pinned usage reader's sandbox and provider relay),
  `internal/daemoncompose/cordon_desktop.go` (decides whether a conformance
  pass may capture and type on a host's desktop, or a desktop-control run
  may be using it),
  `internal/daemoncompose/cordon_check.go` (copies the tree a check runs
  on without following a symlink, and runs an unattended check under the
  class's proof),
  `cmd/freesided/macverify_executor.go` (parses the host executor's
  flags), `internal/daemoncompose/macverify_executor.go` (builds the host
  executor and chooses the durable proof it declares from),
  `internal/domain/wardless_admission.go`,
  `internal/domain/agent_selection.go` (the served-tuple rule admission
  enforces when it resolves a selection),
  `internal/domain/execution_mode.go` (the execution modes, the writer
  class each one runs on, and the resolver that picks a task's mode from
  the project's setting and the task's), `internal/domain/uncordoned.go` (the uncordoned
  class the Simulator and desktop-control settings map a cordoned writer
  to, and each class's capability ceiling and unattended floor),
  `internal/engine/uncordoned_admission.go` (chooses the host an
  uncordoned writer runs on, never one on the daemon owner's account, and
  the proof its admission binds there),
  `internal/store/simulator_launch.go` (refuses, in the admitting write, a
  Simulator run on a host another one holds),
  `internal/store/desktop_control.go` (refuses, in the admitting write, a
  desktop-control run on a host another one holds),
  `internal/store/task_execution_mode.go` (stores a
  task's setting and refuses a stored row naming any mode but
  ward), `cmd/freesided/task_execution_mode.go` (the operator command
  that sets or clears it), `internal/domain/task_slot_verification.go` and
  `internal/store/task_slot_verification.go` (a task's setting that sends
  its cordoned candidates to the slot executor, validated on every read),
  `cmd/freesided/task_slot_verification.go` (the operator command that sets
  or clears it), `internal/admissionauth/`
  (the admission and import authority, which re-checks a recorded
  admission, its path policy, its specification or production marker, and
  its commit author before the driver starts or imports, and its trust
  profile at import), `internal/daemoncompose/claude_driver.go` (the
  daemon's GitHub wiring: the keystore, minter, janitor, and the publish,
  follow-up-filing, and issue-read token sources),
  `internal/daemoncompose/agent_selection.go` (writes the adapter
  conformance record that admission's launch-coverage step reads, and
  binds the proof's launch to a generation's credential volume),
  `internal/domain/agent_conformance.go` (the rule for which runner class
  and launch a conformance row covers, which that step enforces),
  `internal/store/agent_conformance.go` (reads the newest row for a
  launch's class, so one class's proof never answers for another's),
  `internal/domain/session_compatibility.go` (decides whether a successor
  may resume a predecessor's saved session, from admitted facts and the
  adapter's proof), `internal/exec/stage/session_compatibility.go` (asks the
  adapter for those, refuses a resume across invocations or selections, and
  keeps recovery from launching on a saved decision),
  `internal/daemoncompose/cordon_adapter_proof.go` (proves each cordoned
  launch, the Claude and Codex writers', the specifier's, and the
  reviewers', on a host's cordon without letting one vendor's broken line
  withdraw another's coverage, and ends, releases, and deletes what an
  interrupted proof left),
  `internal/daemoncompose/agent_cutover.go` (`reviewCredential` reads the
  setup token a review admission runs with, and `ReviewAdmission`
  re-checks a cordoned admission's launch coverage before it starts),
  `internal/daemoncompose/auth_adopt.go` (`ValidReviewLaunchModel`, the
  model shape a review admission accepts),
  `internal/daemoncompose/model_discovery.go` (reads setup tokens and
  Codex probe credentials and hands them to the host CLI or the probe
  containers that discover each enrollment's models),
  `internal/exec/claude/spec.go` (the credential mount and a cordoned
  launch's arguments), `internal/exec/claude/conformance.go` (the proof
  launch for each cordoned launch and the judge whose verdict decides
  which capabilities its row proves),
  `internal/exec/claude/driver.go` (`AuthStoreVolumes`),
  `internal/claudeinference/driver.go`,
  `internal/claudeinference/launch.go`, and
  `internal/claudeinference/probe.go` (hand the setup token to the host
  Claude CLI on its own pipe, never its environment),
  `internal/exec/capability.go`, and the `CredentialMode`,
  `EgressProfile`, `BackendClass`, and `ExecutionHostID` fields in
  `internal/exec/driver.go` (`BackendClass` decides which runner class's
  stage port handles a start, and `ExecutionHostID` which host it runs on).
  The alternate-agent
  retry, which lets an operator choose another agent's credential after a
  failure, joins them: `internal/domain/alternate_agent_retry.go`
  (the rule an alternate must meet), `internal/engine/alternate_agent.go`
  (the offers and the admission re-gate of a card's agent),
  `internal/engine/alternate_agent_retry.go` (records the choice and
  re-pins a moved task's lines), `internal/store/alternate_agent_retry.go`,
  and `internal/store/production_attempt.go` (authenticates the record an
  attempt cites). Retry admission joins them:
  `internal/engine/production_attempt.go` (admits a retry only over a
  final parent run and writes the retry choice an attempt cites) and
  `internal/engine/production_workflow.go` (re-checks that final parent
  and the specification grant at submission, and authenticates a run's
  terminal). The plain Retry on a failure card joins them:
  `internal/engine/failure_retry.go` (starts one attempt or iteration for
  an accepted Retry only while its card still offers one) and
  `internal/engine/specification_retry.go` (authenticates the Retry
  command a specification iteration cites).
- **GitHub publish, app keys, tokens, and janitor deletes:**
  `internal/publish/`.
- **GitHub tokens outside `publish`:** files that reveal or send an
  installation token, decide where a token-bearing request may go, open
  the keystore, or choose which token source a component gets.
  `internal/projectimage/source.go` (sends the clone token in
  `http.extraHeader`), `internal/projectimage/identity.go` (sends it to
  read the repository's identity, redirects refused),
  `internal/projectimage/auth.go` (refuses any token but the exact
  read-only set for the repository), `internal/projectimage/builder.go`
  (`Options.Tokens`, the source clone and identity requests use),
  `internal/specify/fetcher.go` (sends an issue-read token on in-scope
  research fetches), `cmd/freesided/prelaunch.go` (builds an
  issue-inspection token source and sends its token to read one issue),
  and `internal/gitrun/runner.go` (`TransportBaseline`, which keeps the
  token-bearing clone and publish git off redirects and credential
  helpers). The commands that open the keystore and build the minter,
  janitor, or token source a component gets join them:
  `cmd/freesided/onboard.go`, `cmd/freesided/onboard_control.go` (validates
  in-daemon onboarding requests and serves the onboarding control route over
  the running daemon's App authority, keystore, janitor, and build gate),
  `cmd/freesided/setup.go` (also hands the registration code to the exchange
  for the App key), and `cmd/freesided/preflight.go`.
  The App authority's single-writer gate joins them:
  `internal/daemoncompose/app_authority_gate.go` (`prod`'s start order,
  which takes the writer lock before it opens the keystore and runs
  without a driver when it can't), `internal/daemoncompose/onboard_host.go`
  (lends an executing `prod`'s live App authority store, keystore, janitor,
  scheduler, and `ProjectImageRebuild.RunBuild` gate to the onboarding control
  route, and cancels and joins running onboarding commands before releasing the
  writer lock), `internal/daemoncompose/execution_pause.go`
  (releases a pause, after which `prod` never takes the lock), and
  `cmd/freesided/execution_pause.go` (the operator commands and the
  control route that request and clear the pause). The project readiness
  evaluator joins them: `internal/daemoncompose/project_readiness.go`
  (reads the base ref, fetches the base, and resolves the App bot on the
  publication token).
- **Publication decisions in the engine:**
  `internal/engine/production_publication.go` (replays the import and
  re-gates trust before publishing),
  `internal/engine/production_publication_task.go` (the restart
  reconstruction gate on a decoded publication task),
  `internal/engine/production_publication_progress.go` (decides whether
  a task verifies, skips verification, or recovers a committed outcome),
  `internal/engine/production_publication_completion.go` (authenticates
  terminal and ready records),
  `internal/engine/production_export_record.go` (commits the trusted
  export and the task that replays it),
  `internal/engine/production_publication_outcome.go` (authorizes a
  committed publication outcome),
  `internal/engine/production_verification.go` (resolves the cycle's
  default-branch recipe for cordoned checks or binds the approved image recipe
  for ward mode, runs verification, and stores its verdict),
  `internal/engine/production_remediation_source.go` (authenticates the
  remediation source tree),
  `internal/engine/production_review_gate.go` (decides whether a reviewed
  candidate may reach publication),
  `internal/engine/review_workspace_staging.go` (authenticates an abandoned
  review-workspace staging directory to its invocation before deleting it),
  `internal/engine/production_reentry*.go` (re-earn readiness against a
  new base), `internal/engine/hand_back_reentry.go` (seals the authority
  that adopts a handed-back head Freeside did not push),
  `internal/engine/check_failure_reentry.go` (seals the authority a failed
  required check starts on Freeside's own head, and starts the remediation
  that hands the failed jobs' log excerpts to a remediator),
  `internal/engine/production_handoff.go` (verifies
  the merge into a moved tip and decides whether the handoff may publish),
  `internal/engine/production_rebuild_record.go` (resolves the rebuilt image
  a stored record binds a candidate to),
  `internal/engine/publication_closure*.go` (the
  source-issue closure gate), `internal/engine/publication_render_v2.go`
  (screens agent prose before it reaches GitHub),
  `internal/engine/commit_message.go` (derives and screens the fallback
  commit message published to GitHub, and the recipes replay accepts),
  `internal/engine/follow_up_filing.go` (frames untrusted finding text and
  authored drafts into the follow-up issue a person approves for filing),
  `internal/engine/follow_up_filing_author.go` (asks a model to draft that
  issue and the work kind that picks its one non-policy label),
  `internal/inference/follow_up_filing_author.go` (the draft's schema, which
  refuses a kind outside the enum), `internal/domain/follow_up_filing.go`
  (`GateFollowUpFiling`, which re-derives a filing's repository, labels, and
  milestone from policy and the stored kind),
  `internal/engine/follow_up_duplicate_search.go` (decides from untrusted
  issue text and a model answer whether a finding is filed, and which open
  issue a duplicate verdict names),
  `internal/engine/issue_comment_proposal.go` (frames untrusted finding text
  and a model's reason into the issue comment a person approves, and checks
  the trust profile accepts the workflows the comment starts), and
  `internal/engine/verification_report.go` (reads the verifier's bytes),
  `internal/engine/publication_core.go` (the git publish transport, the
  publication lock, and candidate identity),
  `internal/engine/remediation.go` (authenticates a remediation against
  its adjudication, or a sealed handoff conflict, before it runs or its
  head publishes), and
  `internal/store/publication_authoring.go` (the evidence gate on
  authored prose).
- **Import and handoff:** `internal/importer/`,
  `internal/store/handoff_journal.go`, `internal/exportscan/` (the export
  credential scan that refuses a handoff), `internal/credentialpattern/`
  (the credential rules both the export scan and the importer apply),
  `internal/domain/handoff_check_failure.go` (screens a handoff check's
  evidence and a rejected export's paths with those rules before either
  reaches a card),
  `internal/exec/stage/state.go`
  (the restart reconstruction gate on a decoded intent),
  `internal/exec/stage/pipeline.go` (released-export authentication and
  what restart recovery holds, quarantines, or adopts),
  `internal/exec/stage/driver.go` (decides when recovery may follow the
  current-authority re-check, and runs that re-check off the driver's
  lock), `internal/exec/stage/runner_port.go` (routes a start by its
  runner class, and reads an omitted class as the cordon's on a new start
  and the ward's on a stored intent), `internal/exec/stage/cordon.go`
  (holds a cordoned launch to its intent, and decides what a cordoned
  run's end or recovery commits),
  `internal/exec/stage/acp_writer.go` (derives the one launch an
  Antigravity writer's result may answer for, and refuses a result that
  doesn't prove it),
  `internal/exec/stage/lost_host.go` and `internal/engine/lost_host.go` (end
  an attempt on a host declared lost without asking the host, and keep it
  from being placed again), `internal/engine/closed_workflow_launch.go`
  (ends a closed workflow's attempt that never launched, on any host, and
  decides from the driver's answer that it never did),
  `internal/engine/task_abandonment.go` (decides that only the engine's
  pass ends a closed workflow's unstarted launch), and
  `internal/daemoncompose/task_stop.go` (decides by runner class whether a
  never-launched proof may confirm a task Stop).
- **Live writer and reviewer transcript:** the display-only read of a
  running writer's transcript (#1926) or a running routed reviewer's
  events file (#4398). `internal/liveread/` opens the transcript without
  following links (`openat2` with `RESOLVE_NO_SYMLINKS`) for the static
  reader binary, `internal/ward/` seeds that reader onto a per-run
  read-only mount and runs it from that mount for a writer (#4414) and
  reads a reviewer's from its review container, at the path the
  review's result is read from, `internal/cordon/` reads a writer's from a
  cordoned run's control directory (#3709), and `internal/cordonhost/`
  carries that read from a named host; `internal/exec/stage/live_transcript.go`
  scans it as it grows and withholds it on a match,
  `internal/engine/production_review_gate.go` opens and ends a reviewer's
  tail from its observations, `internal/daemoncompose/live_transcript.go`
  carries what that scan passed to the API, and
  `internal/signet/invocation_transcript.go` decides which invocations it
  serves live (a writer, or a reviewer admitted for the run) and that a
  kept claim wins.
- **Review results:** `internal/reviewjournal/` (turns a reviewer's
  untrusted output into findings, binds each outcome to its request by
  evidence it recomputes on read, and composes the review prompt) and
  `internal/reviewstore/` (the store-backed journal, which re-checks that
  binding on every read).
- **Kept reviewer output:** `internal/signet/review_evidence.go`, which
  serves a routed reviewer's kept output only when the credential screen
  in `internal/reviewjournal/review_evidence.go` passes, and otherwise
  withholds it whole.
- **Batch object reads:** `internal/gitrun/objects.go` (carries untrusted
  object bytes into agent-tree admission and the import and verification
  gates).
- **Fenced-code rules:** `internal/publicationtext/fence.go` (decides
  where GitHub renders code, so the prose renderer keeps the publisher's
  sections out of an author's fence and the publisher keeps its close
  keyword out of one).
- **Strict JSON decoding:** `internal/strictjson/` (the decoder for
  importer, export, stage, publish, and ward input, so what it accepts
  decides what reaches those gates).
- **Verification verdicts, recipe approval, and trusted export:**
  `internal/verify/`, `internal/export/`, `cmd/freeside-export/`,
  `internal/domain/default_branch_recipe.go` (validates the recorded
  default-branch recipe observation that anchors cordoned verification),
  `internal/store/default_branch_recipe.go` (records daemon-observed
  default-branch recipes once and supplies their union to store recipe gates
  while a stored project, enabled or disabled, or a flag-composed daemon's
  served project names that repository and branch),
  `internal/store/entities.go`, `internal/store/readiness.go` (re-runs
  the check-proof recipe gate on write and read, and holds the decode-only
  read the pre-update database check walks proofs with),
  `internal/domain/artifact.go`, and `internal/procbound/killgroup*.go`
  (decides whether a canceled step's group reads as done).
- **Stored build caches:** `internal/buildcache/` (seals cache directories,
  checks records and bytes on unpack, and deletes caches during retention).
- **Approvals, decision binding, and trust records:**
  `internal/store/decision_surface.go`, `internal/store/trust.go`,
  `internal/domain/publication_successor.go` and
  `internal/store/publication_successor.go` (the successor authorities
  that decide which head a cycle publishes and the base its writer starts
  at, sealed and re-gated on read),
  `internal/domain/work_unit_rebase_proof.go` (the verdict that lets a merge
  of a rebased head complete its unit, validated on every read),
  `internal/domain/required_check_failure.go`
  and `internal/store/required_check_failure.go` (the failure record a
  `check_failure` authority names, and the screening of the untrusted log
  excerpts it carries), `internal/daemoncompose/check_failure.go` (reads
  and screens the failed jobs' logs and starts the cycle),
  `internal/daemoncompose/required_check.go` (decides when a failed check
  is rerun on GitHub), `internal/store/handoff_check.go`
  (binds a sealed handoff tip to the audit that observed it, re-checked
  before a remediation starts at that tip),
  `internal/store/shadow_review_configuration.go`,
  `internal/domain/duplicate_search.go` and
  `internal/store/duplicate_search.go` (the duplicate-search record whose
  handle rule decides which issue a verdict names, and the filing gate
  reads before admitting or approving a filing),
  `internal/domain/issue_comment.go`, `internal/domain/issue_comment_ledger.go`,
  `internal/store/issue_comment_ledger.go`, and
  `internal/store/issue_comment_policy_approval.go` (the comment's target
  gate against its search record, the post ledger the dispatcher re-gates
  against its approved instance on read, and the policy approval that
  stands in for a card when `gates.issue_comment` is off),
  `internal/store/follow_up_filing_ledger.go` and
  `internal/store/follow_up_filing_policy_approval.go` (the filing ledger
  the filer re-gates against its approved instance on read, and the policy
  approval that stands in for a card when `gates.follow_up_filing` is off
  and the trust profile accepts the audited `issues` workflow set),
  `internal/domain/decision_surface.go`,
  `internal/domain/closure_approval.go`,
  `internal/domain/agent_decision.go`, `internal/domain/authorization.go`,
  `internal/signet/alternate_agent_retry.go` (binds the decision to an
  offered agent), `internal/signet/publication_reevaluation.go` (binds a
  rerun-trust-evaluation decision to the latest trust profile and decides
  whether a blocked run's conclusion is final),
  `internal/domain/trust_profile.go`,
  `internal/domain/shadow_review_configuration.go`,
  `cmd/freesided/approve_shadow_review.go`,
  `internal/operations/onboard.go` (binds the owner's approval digest to
  the profile it activates),
  `internal/store/effect_proposal.go`,
  `internal/store/image_policy_adoption.go`,
  `internal/signet/image_policy_adoption.go`,
  `internal/domain/host_loss.go` and `internal/signet/host_loss.go` (what
  declaring a host lost covers, and the accepting write that compares it
  with the launches the host holds),
  `internal/engine/image_upkeep_adoption.go`,
  `internal/projectimage/rebuild_gate.go` (repository manifests gate image
  rebuilds), `internal/projectimage/base_inputs.go` (reads the manifests
  and recipe those gates decide from, one listing per commit),
  `internal/projectimage/adoption_params.go` (re-derives from
  the tip's tree the recipe digest, registry hosts, and Swift manifest
  digests an adoption card proposes),
  `internal/domain/image_policy_adoption.go` (`GateImagePolicyAdoption`,
  which decides which refusal a card may answer and what its approval
  records), `internal/daemoncompose/project_loops.go` (chooses the
  registry set that gate bounds each repository's upkeep rebuild with),
  and `internal/projectimage/preparation_gate.go` (re-gates a decoded
  preparation command before it reaches the root launch argv).
  The Antigravity call approval joins them, since it decides which calls
  the daemon starts on the owner's Google plan with no person behind them:
  `internal/domain/antigravity_call_approval.go` (the call kinds and the
  approval's rules) and `internal/store/antigravity_call_approval.go`
  (records the approval with its sign-in, ends it, the gate that
  re-checks it against the current sign-in on its own host before each
  call, and the choice of the open host whose sign-in a call uses).
  `internal/domain/cli_held_home.go` and
  `internal/store/cli_held_home.go` join them (one host's home lease and
  reader holds, which keep a sign-in and a run out of the same home, and
  the recorded lapse that closes a host to Antigravity launches), as does
  `internal/store/cordoned_launch_cap.go` (passes over a host whose sign-in
  ended when it places a launch, and re-checks that sign-in before an
  admitted launch takes a place there) and `internal/engine/readmission.go`
  (re-checks the sign-in of an admitted attempt the driver never started,
  and refuses it or admits it again when that sign-in ended).
  The calls themselves join them:
  `internal/daemoncompose/antigravity_sign_in.go` (records a sign-in with its
  approval under the home's lease, and deletes the new home of one it
  couldn't record), `internal/daemoncompose/antigravity_call.go` (checks the
  approval and holds the home around each model list and usage reading),
  `internal/daemoncompose/cordon_antigravity_review.go` (does the same for a
  review, until its end is proved),
  `internal/daemoncompose/antigravity_content.go` (refuses to send Google a
  repository that GitHub doesn't show an anonymous reader), and
  `internal/exec/antigravity/` (the judge whose verdict decides which
  capabilities the cordoned Antigravity review's row proves).
  The review dispute joins them, since it decides which findings Freeside
  routes and replies to on GitHub without a person:
  `internal/domain/review_dispute.go` and
  `internal/domain/blocking_label.go` (the one rule for which findings wait
  for a person, which reads an external reviewer's blocking label),
  `internal/engine/per_finding_acceptance.go` (splits a round into findings
  that wait and findings already settled, and records neither until the
  card is answered), `internal/engine/review_dispute.go` (derives each
  row's settled route), `internal/signet/review_dispute.go` (checks that a
  decision answers every row without a settled route), and
  `internal/store/review_dispute.go` (re-derives a stored settled route
  from the adjudication and keeps an omitted row's route).
- **Stored run settings:** the instance and project settings records,
  which hold the approved recipe, the allowed paths, and the publication
  repository a run uses: `internal/domain/instance_settings.go` and
  `internal/domain/project_settings.go` (each section's rules and the
  fold that names a missing section), `internal/domain/recipe_binding.go`
  (the onboarding recipe binding a no-image project's admission pins, while
  cordoned verification resolves its recipe from the cycle's default-branch
  commit), and
  `internal/store/instance_settings.go` and
  `internal/store/project_settings.go` (the append-only revisions and the
  check of a project's repository against its `projects` binding), and
  `internal/daemoncompose/settings_gate.go` and
  `internal/daemoncompose/run_settings.go` (the settings gate and the
  loader that re-checks stored settings against current policy before a
  run composes from them), `internal/daemoncompose/project_authority.go`
  (the stored per-task project authority, which folds a task's project
  record and re-checks it against current policy and the project's
  binding before a gate trusts it), `internal/engine/project_authority.go`
  (the authority type the path, repository, recipe, and execution-mode
  gates read, the fixed authority a file composition serves, and the
  repository comparison), `cmd/freesided/settings.go` (the operator
  commands that write the records, each set through that gate),
  `internal/daemoncompose/stored_execution.go` (decides from the stored
  switches whether the installed daemon composes a driver, and which
  recipes and admission floor its store opens under),
  `internal/daemoncompose/served_projects.go` (chooses each served
  project's repository, branch, and image or no-image recipe source, checks
  the record of each project image, refuses serving one repository both with
  and without an image, leaves out a project whose own checks fail, and
  decides when no project uses the ward, after which the daemon runs no ward
  proof), `internal/daemoncompose/containers_off.go` (decides from the
  settings and the database that no ward work is left, after which a start
  skips the container checks), and
  `internal/daemoncompose/host_checks.go` (the start checks that stop that
  composition, including the review instructions kept apart from the
  credential snapshots).
- **Agent bases and daemon-opened tasks:** the admitted agent base
  decides what every project image builds FROM, and a daemon-origin
  submission opens a task with no device behind it.
  `internal/domain/admitted_agent_base.go` and
  `internal/store/admitted_agent_base.go` (the write-once base record,
  whose content address is re-derived on read, and the pointer that
  advances only to a recorded base of its harness),
  `internal/projectimage/agent_base.go` (refuses a Containerfile whose
  images aren't digest pinned and proves the built base before it is
  published and tagged), `internal/engine/agent_base_upkeep.go` (builds
  only from the repository the setting names and only a tip whose pin
  equals the daemon's, and admits only a proven base),
  `internal/daemoncompose/agent_base.go` (re-checks the stored
  `agent_base` setting against the settings gate on every read),
  `internal/domain/agent_base_bump.go` (the fixed bump task text and its
  submission identity), `internal/store/task_submission.go` (the
  daemon-origin gate, which accepts a submission only against a recorded
  repair refusal, or a recorded bump occurrence and, on write, the fixed
  text), and `internal/engine/task_submission.go` (lets only the
  image-repair task past the writer-image readiness check).
- **Control-plane seat:** `internal/domain/control_plane_seat.go`
  (validates the untrusted remote head and decides whether this host holds
  the control plane's one seat, at which epoch, and what is durable:
  implicitly in `standalone`, and only against a freshly observed remote
  head in `portable`).
- **Client authority:** `internal/signet/device.go` (the paired-device
  bearer check and the scope gates each write calls),
  `internal/signet/http.go` (where requests meet it, and which routes and
  command kinds a `submit_only` device reaches),
  `internal/signet/delivery_dispatch.go` (decides which devices are sent
  card content), `internal/signet/pairing.go`, `internal/signet/secret.go`,
  `internal/store/pairing.go`, `internal/store/client_enrollment.go`,
  `internal/domain/device.go`, `internal/domain/pairing_code.go`,
  `internal/domain/client_enrollment.go`, `cmd/freesided/pairing_*.go`.
- **Provider credentials and mint records:**
  `internal/claudetoken/` (the daemon-owned host store for enrolled Claude
  setup tokens and its cordon probe file),
  `internal/credential/` (enrolls a Claude setup token on the host, reads
  enrolled tokens for every launch and probe, decides which stored
  credentials are marked damaged, enrolls, refreshes, and renews a Codex
  subscription store under its lease, and reads the admission-bound
  access-only snapshot a cordoned Codex launch runs on),
  `internal/store/auth_identity.go`,
  `internal/store/codex_reenrollment*.go`, `internal/store/mint_audit.go`,
  `internal/store/installation_mint_audit.go`,
  `internal/store/installation_mint_holds.go`,
  `internal/domain/auth_identity.go`,
  `internal/domain/codex_reenrollment_recovery.go`,
  `internal/domain/generation_integrity.go`,
  `internal/signet/codex_reenrollment_recovery.go`,
  `internal/operations/credential_integrity.go`,
  `internal/daemoncompose/claude_token_store.go` (opens the host Claude
  token store under the daemon's state directory),
  `internal/daemoncompose/claude_usage_sink.go` (selects the host Codex
  usage reader and binds its CLI pin and credential root),
  `internal/daemoncompose/start.go` (retains the configured Codex usage
  reader when execution is gated),
  `internal/daemoncompose/credential_integrity.go` (the live probe that
  reads host Claude token entries, setup-token volumes, and Codex stores),
  `internal/daemoncompose/judgment_credential.go`, and in
  `cmd/freesided/` the files `auth*.go`, `credential_*.go`,
  `enroll_codex.go`, and `renew_codex.go`.
- **Backups that carry credentials and restores that replace data:**
  `internal/store/backup.go`, `internal/store/local_backup*.go`,
  `internal/store/encrypted_checkpoint.go`, `internal/store/restore.go`.
  The pre-update database check joins them: `internal/store/database_copy.go`
  (copies the live database, credentials and all, without reading its
  schema) and `cmd/freesided/check_database.go` (makes, guards, and removes
  that copy, and decides what of its failures may print). The undo of a
  failed update joins them: `internal/store/update_undo.go` (the drain-log
  gate that refuses once the new build lifted the drain, and the file swap
  that replaces the live database) and `cmd/freesided/undo_update.go`
  (takes the daemon lock and maps the gate's refusals to exit codes).
- **Signed Mac releases and updates:** the release tools use signing and
  notarization credentials, and the update path decides which downloaded
  code runs and replaces the app and database.
  `../app/scripts/mac-release-build.sh` (signs the app, its daemon, and the
  host launcher), `../scripts/mac-release.py` (notarizes and staples them
  and signs the feed and archives),
  `../app/Apps/macOS/SparkleReleaseFeed.swift` (reads the signed feed and
  refuses every Sparkle install step),
  `../app/Sources/FreesideCore/ReleaseUpdate.swift` (decides which feed
  entry may be offered), `../app/Sources/FreesideCore/ReleaseArchive.swift`
  (verifies and unpacks the untrusted download),
  `../app/Sources/FreesideCore/ReleaseOperation.swift` (stages it and
  starts the update helper),
  `../app/Sources/FreesideCore/ReleaseDaemonLaunch.swift` (the daemon
  command a sealed release runs and the exclusive rename),
  `../app/scripts/freeside-update.sh` (verifies the staged app before any of
  it runs), and `../app/scripts/mac-update-transaction.sh` (the drain,
  checkpoint, swap, and undo that the helper and the source installer
  share).
- **Migrations that rewrite data:** `internal/store/migrate.go`,
  `migrations/squashed_history.txt` (the applied history a database
  created before the baseline may carry), and any `migrations/*.sql` file
  that updates, moves, or drops existing rows or rebuilds a table. A
  migration that only adds a table, column, or index is Tier B.

### Worked Examples

- **Task lines and routing policy: Tier B.**
  `internal/engine/task_line_change.go`,
  `internal/engine/routing_policy.go`, `internal/store/task_line.go`, and
  `internal/store/routing_policy.go` are Tier B, though their store
  decodes still carry cross-checks from before the tiers. The Tier A
  check sits where the routed agent gets its credential: admission in
  `internal/engine/agent_admission.go` and the mount in
  `internal/exec/claude/spec.go`. The forged-row check that admission
  runs on a task line is Tier A and stays, and so does every
  `internal/store/task_line.go` check that admission relies on: the
  chain check, the id rebuild of each line row, and the binding of a
  change record to its id in `GetTaskLineChange`. Admission reads a
  routing policy's body, not its columns, so the column comparison in
  `scanRoutingPolicy` goes when a unit next changes it.
- **Usage collector: credential handling Tier A, readings Tier C.**
  `internal/daemoncompose/antigravity_call.go` starts the provider's CLI on an
  enrollment's sign-in, so it is Tier A. So is
  `internal/credential/claude_usage_collector.go`, by its path, though it
  makes no request and serves only what writer turns reported.
  The readings it produces, in `internal/usagecollect/`,
  `internal/store/usage_observation.go`, and
  `internal/store/pool_usage_observation.go`, are Tier C.
- **Quota park: Tier B.** `internal/engine/quota_park.go` acts on
  provider readings, but a wrong reading only delays or retries a task; it
  grants nothing.

## Monorepo Scope Discipline

A work unit declares which component directories it touches, in the
branch-name context and the PR body, and changes nothing outside that scope.
This is the manual precursor of Freeside's control-plane path restrictions
(`docs/plan.md` §5.6, §5.8), which the importer will later enforce
mechanically.

- Name the touched components in the PR body; a one-line "Scope:" is enough.
- A cross-component change (typically `api/` plus its consumers `daemon/` and
  `app/`) is **one work unit** and must say so. A spec change and its
  generated-code consumers move together, never in silently coupled separate
  PRs.
- Do not edit a component outside the declared scope to fix something in
  passing; file an issue instead.

## Document Gating

Changes to `docs/plan.md`, ADRs (`docs/decisions/`), and later the
control-plane directories (`policy/`, `prompts/`) are reviewed like code and
gated by **materiality** (`docs/plan.md` §9). A material change (scope,
plan-level acceptance criteria such as phase exits, milestones, sequencing
that affects active work, architecture, risk posture, commitments) is never
batched silently into a feature PR. A wording or clarification change is
recorded in the PR that carries it, not gated separately.

- A material plan change is its own PR, unless the plan change is the direct
  subject of the feature PR; then the PR body calls it out explicitly.
- An ADR is promoted from a decision note (`docs/decisions/README.md`); the
  promotion is its own reviewed change.
- The materiality rules are themselves control-plane policy (plan §9);
  changing them is a material change.

### What Belongs in the Plan

The plan holds what Freeside commits to; mechanism lives at its point of use.
Decision record: `devlog/2026-11-03-1441-plan-content-rule.md`.

- **The test:** would changing this sentence change what Freeside commits to,
  or only how it does it? Only "what" belongs in the plan.
- **In:** purpose, goals and non-goals, operating principles, safety
  invariants and trust boundaries, authority (who owns what), component
  responsibilities, interface shapes that bind several components, roadmap
  and sequencing, risks, and the one-line decision log that links to notes.
- **Out:** table and column names, record fields, hold reasons, error types,
  reader lists for a record, test names, and per-unit acceptance details.
  Mechanism goes to package `doc.go` comments and component READMEs,
  per-unit acceptance to issue contracts, reasoning to decision notes.
- **"In" wins a tie.** An "out" item that is also a safety invariant, trust
  boundary, authority, or shape several components share stays, such as
  which components may read a credential.
- **Moving mechanism out is a wording change** when the commitment stays in
  the plan. A sentence that mixes the two is split: its commitment stays.
  The moved text lands at its destination in the same PR, unless the
  destination already says it.
- **Size check:** a plan section past roughly 150 lines prompts the reviewer
  to ask what in it is mechanism. It is a review prompt, not a limit.
- **Examples, quoted from §5.4 at revision 108.** Kept: "No GitHub write
  credential ever enters any workspace", a safety invariant. Split: "The
  quota park (Section 4) reads the refused window's mark, and a reading's
  reset when the refusal names none, only to decide when a parked attempt
  starts on the line it already has; it never picks an agent, credential,
  or pool." PR #2496 added it to name a second reader. Which component
  reads which field is mechanism and moves; that the park never picks an
  agent, credential, or pool is authority and stays.

## Markdown Conventions

Use **title case** at every heading level in new docs and headings touched by
substantial revisions (`docs/intro.md` is the example). Keep existing title
case; leave other headings alone until a substantive revision touches them.
A heading-only retitle is not a work unit.

A literal path, directory, filename, command, or code identifier in a
heading keeps its exact spelling; title case applies only to the words
around it (`## exporter/`, `` ## Hand Over From `prod` ``). A component
README's H1 may be its directory name, which is such an identifier
(`# daemon`), or a title-cased word for its subject, which reads as prose
rather than an identifier (`# Images`); neither form is converted to the
other.

Keep machine-read record headings exact, including
`### Post-merge obligations` and `### Coordination model`.

## Forge Record

- **Use `freeside-ai/freeside` on GitHub for forge calls.** This project has
  the following forge record:

  - **Host:** `github.com`.
  - **Slug:** `freeside-ai/freeside`. Pass `--repo freeside-ai/freeside` to
    `gh`; never derive the owner from a sibling project.
  - **Consumers:** `babysit-pr`, `land-approved-prs`, `merge-cleanup`,
    and `visual-evidence` read this record before inferring a repository
    from a remote.

- **Worktree disposables:** see `.worktree-disposables`.

## Automated Reviewer

**None.** The owner turned off automatic Codex review on 2026-10-21, so no
bot reviews pull requests.

- **Reviewer:** `none`, an owner decision. Only the owner changes it.
- **Review watch:** invoke `babysit-pr` as step 1 of Handing Off the
  PR. It reads the `none` record above, starts no review watch, scans no
  past PRs, and waits on the PR's CI checks only. Keep the record here: the
  skill doesn't treat the landing record's `Reviewer: none` as one.
- **Before pushing:** follow `docs/agent-workflow.md` §pre-push-review, which
  asks for one fresh-context reviewer when delegation is available and
  otherwise relies on the owner. The owner's review is the final one.
- **No new record from stray activity:** an old summary comment or an
  on-demand `@codex review` is not a reviewer to record; a new record needs
  the owner to turn automatic review back on.

Decision records: `devlog/2026-10-21-0848-retire-codex-reviewer.md` and
`devlog/2026-10-21-1420-await-review-ci-only.md`.

## Landing Record

- **Land approved PRs by label.** This project has the following landing
  record:

  - **Mechanism:** `label`.
  - **Approval:** `approved`, added by a collaborator with the Approver
    permission; agents never add it.
  - **Hand-back:** `needs-rework`.
  - **Approver permission:** `write`.
  - **Stale lock age:** `240` minutes.
  - **Base-advance checks:** none.
  - **Reviewer:** `none`.
  - **Consumer:** `land-approved-prs`.

The record is read from `main`'s tip, so a change to it takes effect only
once it merges. Base-advance checks stay empty because the required check
already reruns on the branch updated to the tip, and the lander waits for it
on that exact commit. The merge-result audit needs each PR's declared scope,
so the lander runs it per PR (Integration Ordering and Merge-Result Audit);
a fixed command here cannot. Reviewer is `none` because the project has no
automated reviewer (Automated Reviewer). Hand-back has its own label rather
than `needs-human`, because `needs-human` is fiat-only (Coordination Gates)
and Freeside will rework handed-back PRs (#3127). Decision records:
`devlog/2026-10-19-1500-landing-record.md`,
`devlog/2026-10-19-1903-permission-based-approval.md`,
`devlog/2026-10-21-0848-retire-codex-reviewer.md`, and
`devlog/2026-11-12-1004-lander-hand-back-label.md`.

## Freeside Review-Loop Bound

The managed review-convergence guidance runs under Freeside's resolved policy:
round counts are emergency brakes, not the normal stopping rule, but policy
exhaustion is still a mandatory stop. When the bound is exhausted or the
result is ambiguous, stop and create a durable AttentionItem. Thrash is an
additional stop condition, not a replacement for policy exhaustion or
escalation.

## Integration Ordering and Merge-Result Audit

Rule 2 (Coordination) carries integration: branch protection's up-to-date
rule makes a PR's branch contain the tip it lands on, and the `required`
check passes on that commit, so the check reruns on every refresh and nobody
revalidates a waiting PR after each base advance. A refresh the author pushes
still gets the review of the refreshed diff in `docs/agent-workflow.md`
§handing-off step 3, and the audit below. The merge-result audit's script
header explains its purpose and guarantees.

- **The owner orders landing.** `land-approved-prs` lands a batch in
  approval order or in the order the owner types (`--order`), and reads no
  typed relation. A `merges-after` relation is therefore enforced only by
  the order the owner approves PRs or types to the landing batch. The
  planner tells the owner at handoff when a unit needs one, and a unit's
  handoff report names any `merges-after` prerequisite that has not merged.
  Record `stacked-on` bases in each unit's Dependencies field (Stacked PRs).
- **Refresh by rebase only.** Refresh a PR branch, including a stacked child,
  by rebasing onto its freshly fetched base, then pushing with
  `--force-with-lease`. Never merge the base into a PR branch, locally,
  through the forge, or through a host tool (`docs/agent-workflow.md`
  §handing-off). Resolve each conflict in the commit that owns the change
  and recheck that every rebased commit is green. Refresh before handoff
  only for a conflict or a landed change that needs a fix in this PR, such
  as another contract unit whose change this contract PR's generated
  consumers must be regenerated against (Contract Changes). Decision record:
  `devlog/2026-10-06-1236-rebase-base-refresh.md`.
- **Read a conflicted rebase (rule 3).** After a rebase that conflicted,
  read what the resolution changed with `git range-diff` and leave the
  rebase record. The record has two forms: the author's, the range-diff
  reading in the PR's Verification section after a rebase the author ran;
  and the lander's, the PR comment with the range-diff that a
  `land-approved-prs` batch posts when it rebased or reworked the PR beyond
  a clean rebase (that skill's Comments and the Batch Report).
  `scripts/landing-measures.py` counts both, within the limits its header
  states. Detail: `docs/coordination.md`
  (Reading a Rebase).
- **Run the audit before handoff and after each rebase.** Fetch the default
  branch and run
  `scripts/merge-result-audit.sh origin/main <head-branch> <allowed-path>...`
  against that exact tip, allowing only the unit's declared paths. Read the
  whole printed change set; an in-scope reversion still passes the audit.
  Name that tip's SHA in the handoff report's Status line
  (`docs/agent-workflow.md` §handing-off step 7), not the PR body. A
  passing audit needs no other record; a failing one means the PR is not
  ready to merge. A clean rebase can change the paths a branch touches by
  following an upstream rename, so until the audit's scope check runs in
  the `required` check, it runs after every rebase: the author runs it
  after a rebase the author ran, and the landing batch runs it per PR by
  hand after each rebase it makes, because the Landing Record names no
  base-advance checks (`devlog/2026-10-19-1500-landing-record.md`).

<!-- agents-md:managed:branches -->

## Branches

All work lands through a PR. Resolve the default branch (`main` in the
examples) and update it from its remote. Then create an ordinary work-unit
branch from that exact tip. Never start from the current feature branch. Only
a declared stacked PR may use another base.

Use atomic commits and a real merge commit. Let a human decide when to merge.
Never commit directly to `main`, even for a small change. Direct commits break
the `--first-parent` history.

Name a branch `<type>/<short-kebab-slug>`:

- Choose a Conventional Commits type: `feat`, `fix`, `refactor`, `docs`, or
  `chore`.
- Use two to four kebab-case words for the work unit.
- Use exactly one slash. A bare `feat` can't coexist with `feat/x`.
- Omit ticket numbers, dates, and owner prefixes.
- Add an owner segment, such as `bnw/feat/...`, only when several people or
  agents work in parallel.

Examples:

```text
feat/worksheet-promotion
fix/pane-focus-race
chore/swift-format-sweep
```

Merged branches may auto-delete. If the repository doesn't do that, delete
the branch after merge.

**Plan concurrency before creating worktrees.** Keep coupled work in one work
unit, an explicit dependency chain, or a declared stack. Separate worktrees do
not make dependent changes safe to run in parallel. Before substantive work,
use the project's claim visible on the code host for an assigned concurrent
unit, when one exists. A claim only tells others that someone is already
working; it isn't permission to start.

**Isolate every implementation work unit.** Use a dedicated worktree or an
equivalent separate checkout when the platform and session support one. Create
it from the freshly updated default-branch tip. For example:

```sh
git worktree add <path> -b <type>/<slug> <default-branch>
```

Use the primary checkout only when the user or project requires it, or the
platform can't create another checkout. This can happen with no multi-checkout
support or a sandbox pinned to one directory. In that case, serialize work on
one correctly based branch, report the exception, and never run concurrent work
units in that checkout.

After merge, remove the worktree while standing outside it:
`git worktree remove <path>`.

Work that depends on an open PR may stack on its branch. See Stacked PRs under
Pull Requests.

<!-- /agents-md:managed:branches -->

<!-- agents-md:managed:pull-requests -->

## Pull Requests

One PR represents one work unit. Review it as a whole and merge it with a real
merge commit. Commits explain each atomic decision; the PR explains the full
change.

- **Write an imperative title of at most 72 characters.** Name the outcome,
  without a type prefix, ticket number, or other tracking text. The title and
  PR number become the whole merge-commit message in the intended setup. Write
  it for `git log --first-parent`.
- **Use the PR template for the body.** Include Why, Scope, What,
  Departures, Screenshots for UI changes, optional Review Notes, and
  Verification. Departures is required; write "None" when nothing departs.
  Key any commit map by subject, not SHA. Start verification bullets with
  `Passed:`, `Checked:`, `Attempted:`, or `Not run:`. Before writing or
  updating the body, read `docs/agent-workflow.md` §pr-body. For a UI change,
  meet its Screenshots requirements.
- **Self-review the full diff in the PR files view.** Look for stray changes,
  debug code, scope creep, and accidental files. This catches accidental
  changes; it doesn't check whether the solution is correct.
- **Integrate the PR with the base as its landing check requires.** Follow
  `docs/agent-workflow.md` §handing-off step 3, which says when a base move
  calls for another check. A landing check reruns CI, not review; a refresh
  you push restarts the review watch.
- **Use fresh eyes for substantive review.** Reviewing your own work in the
  same conversation shares the author's blind spots. A review in a fresh
  conversation is more independent. A bot from another provider or a human is
  stronger. Rely on a bot or human before handoff. Before pushing risky work,
  or any work without a bot reviewer, read `docs/agent-workflow.md`
  §pre-push-review. Risk means a destructive path, a credential-leak
  surface, a returned-object trust boundary, a contract change, or untested
  behavior.
- **Record an automated reviewer you observe.** If the project has no record
  for that reviewer or signal, and its reviewer record isn't `none`, read
  `docs/agent-workflow.md` §reviewer-record and update the project record
  before handoff.
- **Judge review comments on their merits.** Fix real findings. Decline
  speculative, contrived, or already-fixed findings with a one-line reason.
  Do not comply automatically.
- **Reply after the fix is final and pushed.** Reply inline with the outcome:
  the final commit SHA for a fix, or the reason for a decline. Then resolve the
  thread. Fold all fixes from one round into their owning commits and push once
  before replying. Resolving every thread isn't a merge gate; a reasoned
  outcome is.
- **Fix the whole defect class.** Search the file and repository for the same
  pattern and fix every instance in one push. For validation or parsing code,
  read `docs/agent-workflow.md` §review-convergence before widening a pattern.
- **Keep reviewing while blockers remain.** Correctness, security, data loss,
  broken invariants, and red CI always require another round. Decide severity
  yourself; the reviewer's label is only evidence. When a reachable defect's
  severity is unsure, treat it as blocking. When its reachability is unsure,
  trace the callers or run the case before patching.
- **Raise the bar as rounds continue.** After the early rounds, when a finding
  recurs, or when findings cite code an earlier round added, read
  `docs/agent-workflow.md` §review-convergence before deciding on another
  round. Before handoff, mark every finding fixed, declined, deferred, or
  explicitly outstanding.
- **Keep the PR body current.** When review adds commits or changes scope,
  update Scope, What, Departures, and Verification, and any commit map. Keep
  each finding's outcome in its inline reply, not a permanent feedback
  section. Once images are hosted, start a later body edit from the live body.
- **Keep the intended repository rules.** Use merge commits only, disable
  squash and rebase merges, use title-only merge messages, and auto-delete
  merged branches. Do not re-enable a disabled method. Enforce these rules
  manually where repository settings don't.

### Handing Off the PR

A PR is ready to hand off when it's open, green, self-reviewed, has no
unhandled threads, and has no outstanding review activity. After opening the
PR, read `docs/agent-workflow.md` §handing-off and follow its sequence.
End with the report its step 7 defines.

Once the approver approves a PR to land, stop pushing to it unless you are the
landing batch. Turn off any auto-fix, CI repair, or review watch the platform
runs for it, where the platform offers that control; otherwise tell the
approver which automation still runs.

If the user asks you to merge, read
`docs/agent-workflow.md` §merge-and-resync first and follow it step by step.
Do not merge or resync from memory.

### Reviewing a PR

Before reviewing a PR, read `docs/agent-workflow.md` §reviewing-a-pr and use
its review bar.

### Stacked PRs

Before creating a branch or PR that depends on another open PR, read
`docs/agent-workflow.md` §stacked-prs. Name the base explicitly; never inherit
it from the current checkout.

<!-- /agents-md:managed:pull-requests -->

<!-- agents-md:managed:commits -->

## Commits

History supports diagnosis, review, and learning. Keep each commit useful for
all three.

- **Keep one concern in each commit, and keep every commit green.** Split a
  commit whose body needs separate labels such as Correctness and Performance.
  Each commit must build and pass tests on its own. Never leave a red
  intermediate state that breaks `git bisect`.
- **Explain why in the body.** Use specific body text wrapped at 72
  characters. Link the work unit's decision note when one exists. Report a
  meaningful change as a delta, such as "27 to 36 tests", not an absolute
  claim such as "36 tests green" that will go stale.
- **Never commit secrets.** Keep credentials, tokens, keys, and `.env` values
  out of commits. Name the secret and use a placeholder in examples.
- **Separate mechanical churn.** Put formatting, renames, and moves in their
  own commit. Add that commit to `.git-blame-ignore-revs` in the same change,
  then enable it locally with
  `git config blame.ignoreRevsFile .git-blame-ignore-revs`.
- **Fold review fixes into the commit that caused them.** This includes issues
  found by review or self-review. Do not append an "address review" commit.
- **Keep every folded commit green.** Fold only on an unmerged feature branch.
  After merge, use a new commit. Update the matching active decision note in
  the same operation when one exists.
- **Force-push safely after a fold.** Use `--force-with-lease` on the feature
  branch. Never force-push `main`. The reset, amend, or rebase mechanism is
  your choice.
- **Push before replying to review.** The inline reply must cite the final,
  pushed SHA that contains the fix. A separate review-fix commit left on the
  branch means the fold is unfinished.
- **Never squash-merge multi-commit work.** Use a real merge commit so
  `git log --first-parent` shows the work-unit story and the full log preserves
  its atomic commits. Put narrative subjects such as "Walking skeleton:
  end-to-end flow" at the merge or PR level.

<!-- /agents-md:managed:commits -->

## Mechanical Commit-Message Checks

Before the first commit in a clone, run `git config core.hooksPath .githooks`.
The commit-message hook is best-effort; range-mode CI over recorded commits
is authoritative. Before committing, read `scripts/check-commit-messages.sh`'s
header for the rules and hook limitations. Check a branch locally with
`bash scripts/check-commit-messages.sh origin/main HEAD`.

The same opt-in enables the `pre-commit` hook that regenerates the tracked
API client when any of its inputs is staged; CI's `generate` job remains the
backstop.

<!-- agents-md:managed:done -->

## Definition of Done for an Increment

An increment is done only when it's running and exercised by the end of the
work session. "Code complete" or passing tests alone isn't enough.

Before calling the work done, confirm that the build succeeds, tests pass,
and lint and formatting are clean.

<!-- agents-md:project:done-checks -->

- Docs coherent: README, AGENTS.md, and docs/plan.md do not contradict
  each other for the touched scope
- Scope declared: the PR body names which component directories the work
  unit touches (see Monorepo scope discipline)
- Merge-result audit run against freshly fetched `origin/main` before
  handoff, the checked tip's SHA named in the handoff report (see
  Integration ordering and merge-result audit)
- `bash scripts/check.sh <component>` passes for every component in scope;
  for `scripts/` that includes its regression suites and the vocabulary
  check
- Decision note written or updated when the work hits a Decision notes
  trigger or the mandatory-note list; most work needs none

<!-- /agents-md:project:done-checks -->

<!-- /agents-md:managed:done -->

## Coordination

Coordination state lives in GitHub and git, never in status files. Issues
persist every work unit that outlives a direct, session-contained assignment;
this section holds the gates that govern finding, claiming, and finishing
one. Runtime AttentionItems (docs/plan.md §4) are a different system: this
section governs building Freeside, not running it.

Three rules govern parallel work:

1. A unit starts when it is authorized, nobody holds its claim, and every
   unit it lists as `starts-after` has merged.
2. A PR merges only after the required checks pass on its content combined
   with the tip it lands on.
3. A unit that must be written against another unit's result lists it as
   `starts-after`. Everything else, including a conflict in text, is
   resolved at landing, and after a rebase that conflicted, the author reads
   what the resolution changed.

Rule 2 proves what the required checks test and nothing else; Integration
Ordering and Merge-Result Audit holds the landing mechanics. Decision record:
`devlog/2026-10-26-1505-start-freely-validate-at-landing.md`.

The gates below bind every session and live here. The mechanics that
implement them (the work-unit issue shape, the claim-lease protocol, the
session-start queries, the migration protocol, reading a rebase, session end,
the escalation rules, and Freeside's additions to the tracker format) live in
[`docs/coordination.md`](docs/coordination.md). Read it before claiming a
unit, creating a work-unit issue, filing a deferral, starting an issue-backed
session, creating or updating a tracking issue, or starting any work that
carries dependencies or blockers.

### Work Units

Every work unit carries the contract defined under Default Agent Finish Line.
A direct, session-contained user assignment may keep it in the prompt and PR.
Scheduled work, backlog work, work that spans sessions, and work involving
more than one agent need a work-unit issue; when a direct task crosses one of
those boundaries mid-flight, promote it to an issue before continuing.
Scheduled self-selection (the scheduling door under Pickup in
docs/coordination.md) remains this project's explicit self-selection opt-in,
unchanged by the persistence rule.

One issue per issue-backed work unit, created from the work-unit template;
its Dependencies field takes only the typed relationships `starts-after`,
`merges-after`, and `stacked-on`, and an unknown or materially ambiguous
relationship is recorded as `starts-after` until the planner resolves it.
The template's fields, the labels and milestones, the §11 three-state wave
resolver (open issues carrying the `tracker` label and a milestone), and the
definition of **scheduled** (a milestone plus a listing on the current
tracking issue, set together by the planner) are in docs/coordination.md
§Work-Unit Issues. Every tracker's shape is in
[`docs/tracker-format.md`](docs/tracker-format.md), with Freeside's additions
under Tracking Issues in docs/coordination.md. Fiat (`Plan #N`, `Handle #N`)
is independent of wave state; the scheduling door exists only in active-wave
state.

The planner is the planning role: the owner, or a session the owner runs for
it. It assigns milestones and tracker listings, writes `starts-after` edges,
and runs the deferral sweep. It assesses no pairs and orders no integration;
the owner orders landing (Integration Ordering and Merge-Result Audit). A
`Plan #N` session is a planning session, not the planner: it makes only the
writes the Planning stage allows (Work-Unit Stages).

### Forge Edits

For routine issue, comment, plan, and tracker edits, accept a small risk of
recoverable concurrent-update errors. Ordinary care is sufficient:

- **Honor existing claims and reservations.** Coordinate with known
  overlapping writers, including writers to a shared tracker.
- **Read before editing and verify afterward.** Read the target and relevant
  baseline, preserve unrelated text, then verify the saved result. Read-back
  confirms the observed content; it cannot prove no concurrent edit was lost.
- **Recheck for a reason.** Refresh evidence when a change could affect the
  result. Don't repeatedly check unchanged state or restart planning for
  unrelated default-branch movement. This does not relax implementation's
  integration checks.
- **Repair from current records.** Reconcile observed conflicts and partial
  updates within authorized scope. Complete straightforward repairs; ask only
  when the resolution needs judgment. Report anything still incomplete, and
  never restore an old whole-body snapshot over someone else's edits.
- **Do not require unavailable forge guarantees.** Missing writer locks or
  atomic transactions do not block routine edits. No additional reservation
  scheme or permanent incomplete-state marker is required.
- **Keep consequential gates.** When an edit could start work or materially
  change authorization, apply the claim, relationship, and authorization
  checks below. Unverifiable required state and unresolved conflicts still
  block the dependent action. Never report an incomplete update as complete.

### Coordination Gates

These bind every session; docs/coordination.md holds the protocol that
implements and verifies each one. Each gate states what to check and for
which work. Keep that shape when editing, because a gate that names only a
condition is inert until something else tells you to go look.

- **Labels never authorize work.** An issue becomes agent-actionable through
  exactly two doors: scheduling (a planner sweep assigns its milestone and
  lists it on the current tracking issue, so this door is open only in
  active-wave state per the §11 resolver) or fiat (the human hands its number
  to a work-unit session, independent of wave state). Never select work by
  label or by browsing open issues.
- **`needs-human` is never agent-selected.** It stays unmilestoned and
  fiat-only, and returns to a session by fiat after the maintainer acts.
  The lander's pull-request hand-back is a different label, `needs-rework`
  (Landing Record): it marks a PR that could not land and carries no
  fiat-only rule.
- **One claim per unit.** Before claiming, check the unit's own claims and
  planning reservation. After posting, repeat that query; among claims on the
  unit, the earliest forge-issued claim comment wins by `created_at`, then
  numeric comment ID, and a claim counts only before its written expiry. A
  losing claimant deletes its claim comment and stops. A daemon claim wins
  whatever the order: a session that finds one deletes its own claim
  comment, stops, and reports the overlap. A marker or PR counts only from the
  authors `docs/coordination.md` (Claiming) names: the owner, members,
  collaborators, and, for a daemon claim or a PR, the project's Freeside
  App. A claim or reservation on another unit never blocks yours. A bare
  cross-reference (`Refs #N`) is never a claim, and no new empty claim
  commits are created.
- **Claim state is verified, never assumed.** A comment or PR API read or
  write failure at any step fails closed: work does not begin, or continue
  past the failed step, while claim state cannot be verified.
- **Typed relationships govern start, landing order, and stacks.** Check
  every relationship before starting, whatever shape the work takes; a
  direct, session-contained assignment carries the same relationship contract
  as an issue-backed unit and reaches this gate without claiming anything.
  - `starts-after`: the prerequisite must be merged before the unit starts.
  - `merges-after`: never blocks start, for any unit. Name a prerequisite
    that has not merged in the handoff report; only the owner's approval
    order or `--order` to the landing batch enforces it (Integration Ordering
    and Merge-Result Audit).
  - `stacked-on`: names the intended base branch. Use that branch explicitly
    while the base PR is open and verify any existing child stays based
    there. After the base merges the relation is satisfied, but an existing
    child PR must be retargeted to the default branch before it can
    integrate.
  - Treat an unknown or materially ambiguous relationship as `starts-after`
    until the planner resolves it.
  - A leftover `exclusive-with` or contract-assessment line in an older
    issue is retired, not unknown: it gates nothing, and the planner deletes
    it when it next edits that field (`docs/coordination.md`, Relationship
    Types).
- **Start without comparing scope with open work.** Whatever shape the work
  takes, rule 1 is the whole start check: authorization, the unit's own
  claim, and its `starts-after` prerequisites. Don't compare your scope with
  other claims or open PRs, wait on another unit's reservation, or count
  open contract units. Overlapping edits and textual conflicts resolve at
  landing (rule 3).

### Contract Changes

Shared packages (domain types, migrations, the
StageDriver/ReviewSource/RunnerBackend interfaces, the API schema) change only
through `kind:contract` units, each in its own PR and merged before
dependents start: a unit written against a contract change lists it as
`starts-after` (rule 3). `kind:contract` is a classification that invokes
this contract review and verification; it implies no relationship to any
other unit and no limit on how many contract units are open. A contract PR
carries its required generated consumers and mechanical adapters (the
cross-component one-work-unit rule under Monorepo Scope Discipline). It may
also carry its first behavioral consumer, under the conditions in
`docs/coordination.md` (Splitting a Unit); all other downstream feature work
waits for the merge. Other work never edits shared packages in passing:
needing a contract change means filing the contract issue and listing it as
`starts-after`. A change to a shared package that `freeside-comment-proof`
(including `--allow-package-doc` for `doc.go` package-doc edits) passes
changes no contract and needs no `kind:contract` unit (Assurance Tiers,
Classification).

Contract units need no coordination rule beyond rule 3, because of how a
contract change is made:

- **A breaking change fixes every user in the same PR.** Another open unit
  that still uses the old shape fails to compile or fails a test at landing.
- **A change of meaning is a rename in the same PR.** A field that keeps its
  shape but means something new gets a new name, so every open PR using the
  old name fails to compile at landing and its author has to look.
- **Stored data is the exception.** Rows and stored documents already exist
  under the old shape, so a change to them is added first and migrated.
- **Generated files meet at landing.** When another contract unit lands
  first, the second rebases and regenerates its consumers (Integration
  Ordering and Merge-Result Audit).
- **Migrations keep their numbering.** Take the next number; when another
  migration lands first, rename yours behind it at rebase; every migration
  after 0099 declares each name it removes with a `-- drop:` line, which
  `TestMigrationsDeclareDrops` enforces. Two migrations that rewrite the same
  rows, or rebuild one table, are written one against the other's result, so
  the planner orders them with `starts-after`. Detail: `docs/coordination.md`
  (Migrations).
