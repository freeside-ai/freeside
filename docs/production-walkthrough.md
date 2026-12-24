# Production Walkthrough And Recovery

Real work runs on the installed `prod` daemon, from its stored settings
([Run The Installed Daemon From Its Settings](../daemon/README.md#run-the-installed-daemon-from-its-settings)).
This runbook covers the deputy, the attended run of an unreleased build that
exit runs use. `freesided deputy -root <root> -listen <host:port> -prod-daemon <path>`
is one process that composes its driver from the root's stored instance and
project settings and serves the run's daemon under `prod`'s App-authority
writer lock until you stop it (taking no rig lease and reading no
`settings.json` at start). Its flags, stored-settings preparation, start-up
order, and what it writes are in the daemon guide,
[Run An Unreleased Build With The Deputy](../daemon/README.md#run-an-unreleased-build-with-the-deputy).
This runbook covers operating one: pausing `prod`, starting the deputy,
submitting work, reading the proof, ending it, resuming `prod`, and
recovering when something goes wrong.

The deputy has no automatic deadline and reads no stdin. It keeps serving the
same database, state root, and listener to the paired Mac and iPhone after
publication, until you end it ([Complete Deliberately](#complete-deliberately)).
Closing its shell is an interruption, not a completion.

For a task-specific Stop exercise, follow the
[controlled cancellation check](task-cancellation-check.md). It records runtime
evidence separately from the walkthrough's publication and shutdown checks.

## An Exit Run In Order

An exit run is this runbook from start to finish. The exit-run skill
(`.claude/skills/exit-run/SKILL.md`) says where to stop for the operator,
whether a step counts, and what to record; each step's procedure is in the
section it links.

1. Prepare with nobody booked (the exit-run skill, Prepare Without The
   Owner), on the build the real run will use and before `prod` pauses.
   Its center rehearses the real configuration on an `ephemeral` root of
   its own: `bash scripts/exit-root.sh --rehearse --pass
   <label> --template <dir> --build <sha> <name>` builds the real project's
   image, runs its recipe proof, and probes the real lineup on that image
   ([Rehearse Before The Real Run](#rehearse-before-the-real-run), **The
   real configuration**). It needs no App authority, so `prod` needs no
   pause, but its build and probe VMs run outside `prod`'s memory budget:
   the **Headroom** check there comes before each rehearsal.
2. Pause `prod` when it executes, before any command that takes the App
   authority: the pre-spend checks, the first `exit-root.sh` pass after
   the rehearsal, or the deputy
   ([Pause Execution For A Deputy Run](../daemon/README.md#pause-execution-for-a-deputy-run)).
3. Write the real run's settings and inputs
   ([The Inputs And What Refuses Them](#the-inputs-and-what-refuses-them)),
   with the writer lineup chosen under
   [Choose The Real Run's Writers](#choose-the-real-runs-writers), then run
   the pre-spend checks on its root ([Start And Verify](#start-and-verify)).
   Preparation has already written them as a template, and the run uses
   those files unchanged: stand the root up with
   `bash scripts/exit-root.sh --template <dir>` from it
   ([Rehearse Before The Real Run](#rehearse-before-the-real-run)). That
   template leaves `repository.base_sha` out, so every run renders the tip
   of `main` it fetches.
4. Stand up a fresh root for the fixture pass with `bash
   scripts/exit-root.sh --pass fixture` on the build the real run will use
   and run the pass, then any seeded pass the exit contract names that needs
   no device ([Rehearse Before The Real Run](#rehearse-before-the-real-run)).
5. Prepare the operator's devices
   ([Prepare The Operator's Devices](#prepare-the-operators-devices)),
   then run any seeded pass the operator checks on a device.
6. Enroll the reviewer when the real root's review store doesn't exist yet
   ([Enroll The Reviewer Before The First Start](#enroll-the-reviewer-before-the-first-start)),
   then start the deputy on the real root, pair the clients the run needs (in
   an exit run, the ones its contract names or a row's own condition brings
   in), set up and test
   the iPhone's notifications when a gate names one, and resolve a retained
   root's health items
   ([Start And Verify](#start-and-verify)). When the exit contract routes,
   set the routing policy and read it back once the root is prepared
   (`auth prepare` and `settings import`), before the submit (same section).
7. Submit the target from the CLI ([Start And Verify](#start-and-verify)),
   or, in client-target mode, the visibility seed and then the composer's
   task ([Submit A New Task From A Client](#submit-a-new-task-from-a-client)).
8. Follow the task record through the specification, approved by a person when
   the exit contract tests that gate and accepted by policy otherwise (the
   exit-run skill, Run the Deputy, step 4), to publication ([Start And
   Verify](#start-and-verify)); a client-composed task follows [The
   Exercise](#the-exercise).
9. Decide the closure card, walk through the ready card, and merge
   ([Walk Through, Merge, And Raise The Alerts](#walk-through-merge-and-raise-the-alerts)).
10. Wait for the completion fact and raise the alerts (same section).
11. Apply the record checks to the final task record
    ([Start And Verify](#start-and-verify)).
12. End the deputy ([Complete Deliberately](#complete-deliberately)).
13. Resume `prod` once the last deputy pass has ended
    ([Pause Execution For A Deputy Run](../daemon/README.md#pause-execution-for-a-deputy-run)).

## Start And Verify

Write `<root>/daemon/settings.json`, mode `0600`, with every key the daemon
guide's `freeside-deputy-settings-v1` settings table lists (used as input to
`freesided auth prepare`, `freesided settings import`, and `freesided
prelaunch`; `freesided deputy` itself composes from the stored settings in
`<root>/daemon/freeside.db`). Every path in it is absolute and clean, and JSON
expands neither `~` nor `$HOME`, so write each one out in full. The three trusted prompt
packages ship in the repository, so no operator authors one: in a checkout of
the approved default-branch commit, set `prompts.prompt_package` to
`<checkout>/prompts/phase-1a/implementer.md`,
`prompts.specification_prompt_package` to
`<checkout>/prompts/phase-1a/specifier.md`, and
`prompts.remediation_prompt_package` to
`<checkout>/prompts/phase-1a/remediator.md`.
The daemon admits the content digest of these exact bytes; a workspace copy is
never prompt authority.

The production daemon keeps running during the run (#2080), but without
execution. The installed `prod` executes real work when its stored settings
turn execution on, so pause it before the first command that takes the App
authority and resume it after the deputy ends
([Pause Execution For A Deputy Run](../daemon/README.md#pause-execution-for-a-deputy-run)).
A paused `prod` serves without a driver and never opens the App authority's
files, so the run stays their only writer
([plan §10](plan.md#environments-prod-dev-and-ephemeral)). Both sides check
this. Beside an executing `prod`, the deputy's start refuses on the App
authority writer lock and names `freesided execution pause`. Before opening
the authority, the deputy also reads `prod`'s execution mode over its control
socket and fails when `prod` reports a driver or advertises a socket that does
not report its mode, so the installed app must include #2080; an older
installed build fails the check. A stopped `prod` passes it, so confirm `prod`
is running before the start:
`"$HOME/Applications/Freeside.app/Contents/MacOS/FreesideMac" daemon status`
must exit 0 and print `health=reachable` (app/README.md, Control The
Supervised Daemon From A Command). While the deputy holds the writer lock (or
while a production rig lease manifest from `prelaunch` exists, live or stale),
`freesided -environment prod` runs without a driver. Choosing **Stop** or
**Start** mid-run changes nothing for the run, and the deputy never stops or
restarts `prod`.

The run uses `prod`'s own App authority, where the App's single authority
lives ([plan §10](plan.md#environments-prod-dev-and-ephemeral)). `freesided
deputy` derives `prod`'s App state and credentials directories from the
`prod` state root (`<home>/Library/Application Support/Freeside/daemon` and
`<home>/Library/Application Support/Freeside/credentials`); in
`settings.json` for `prelaunch` and `settings import`, set `prod.app_state_dir`
and `prod.app_credentials_dir` to those exact paths with `<home>` written out.
While holding the writer lock, the deputy asks the installed `freesided`
(`-prod-daemon`, normally
`<home>/Applications/Freeside.app/Contents/Resources/freesided`) which App
authority formats it reads, and refuses to start if that build predates #1583
or can't read what this build writes. Install the current app before the
first run.

Once, before the first run after #1583, move the App authority that earlier
runs kept in their own directories into `prod`'s, with **Stop** chosen and no
run active. Pass the old directories:

```sh
bash scripts/move-app-authority-to-prod.sh <old-app-state-dir> <old-app-credentials-dir>
```

The script moves both or neither, and stops without
changing anything when `prod` already holds App state or credentials, when a
rig lease exists, when `prod` is running, or when a source holds a file it
doesn't recognize or no App registration. It never
merges two authorities: resolve such a stop by hand. It keeps each source,
renamed to `<dir>.moved-to-prod-<timestamp>`, so a stale setting fails loudly.
It never deletes them; remove them yourself once a run has published through
`prod`'s directories.

Build `freesided` from a clean checkout of the reviewed commit, stamping that
commit as its version. In `daemon/`:

```sh
go build -ldflags "-X main.version=<sha>" -o <dir>/freesided ./cmd/freesided
```

`<sha>` is the checkout's commit (`git rev-parse HEAD`). The composition
preflight's `daemon_build` check refuses a build whose version is empty,
`devel`, `(devel)`, or ends in `-dirty`, and a plain `go build` reports
`(devel)`.

Before the start, run every pre-spend check in one command, with the files
the run will submit:

```sh
freesided prelaunch -root <root> -task /absolute/spec.md -policy /absolute/policy.json \
  -publication /absolute/publication.json -work-unit /absolute/work-unit.json
```

It exits 0 only when no check failed, and writes the JSON it prints to
`<root>/daemon/prelaunch.json`. A failed check carries its `fix`, and
`first_missing` names the first onboarding step the root lacks; on a fresh
root that is the agent tree ([The First Start](#the-first-start)). It takes
and releases the rig lease, so run it before the deputy starts. Its lineup
probe spends one minimal call per lineup launch; `-no-live` skips it
([Run The Pre-Spend Checks Before A Launch](../daemon/README.md#run-the-pre-spend-checks-before-a-launch)).
With live on it also reads the task's issue through the App's grant, so an
issue the App can't read, or one already closed, fails here and not in the
run; `-no-live` skips that read too.
A failed `images` check names the pinned reference the local container store
no longer holds; [Reseed A Pinned Image That Stopped Resolving](#reseed-a-pinned-image-that-stopped-resolving)
restores it.

Then start the deputy and keep its shell open (using the exact `ready:` line
`exit-root.sh` printed):

```sh
freesided deputy -root <root> -listen <host:port> -prod-daemon <installed-prod-freesided> -memory-budget-mib <MiB>
```

Once the daemon serves, its readiness line on stdout gives the `api_url`, a
pairing code, and the code's `expires_at`, and stderr names the
`pairing-code` command that mints a new one. When its stored settings compose
a driver, it logs `freesided deputy: not ready for submissions on <db> yet:
<reason>` while an enabled project's readiness gate still refuses new work,
once for each distinct reason, then `freesided deputy: ready for submissions
on <db>` once the gate admits it; a driverless start (missing, refused, or
switched-off settings, or a host-check or composition failure) raises the
blocking `system_health` card and logs neither. Everything under `<root>/daemon`
is private: the database, the adoption report and log, the agent-tree patch,
and the attached app's credential. Do not upload it.

When the run uses the Mac (in an exit run, when its contract names it or
a Mac row's own condition holds),
attach the Mac client before the submit, from a second terminal, with the
`client=` command `exit-root.sh` printed:

```sh
bash <root>/builds/<sha>/src/scripts/dev-instance.sh --attach <root>
```

It builds the Debug app from the deputy's own source tree, waits for the
deputy to serve, and opens the app on it with the startup code filled in.
Pair it; the app keeps that pairing in `<root>/daemon`, so it reconnects
after a deputy restart and reopens paired after it quits, until the root is
deleted. The deputy logs a warning for each card it opens while no device
is paired.

When the exit contract routes the real task, set the routing policy now,
from a second terminal, and read it back before the submit. The router
reads the current revision at a task's first admission, so a task
submitted first runs on the lineup and keeps no routing proof (#2386). On
a fresh root this is the earliest the policy can be set: `routing set`
refuses an enrollment the store lacks, and `auth prepare` adopts the
enrollments before the start. On a retained root `prelaunch.json`'s `routing_policy`
already shows what is set; setting the same orders again records nothing.
With the deputy running, both commands go through it
([Set The Routing Policy](../daemon/README.md#set-the-routing-policy)):

```sh
freesided routing set -db <root>/daemon/freeside.db \
  -agent-tree <agent_tree.checkout> -agent-tree-commit <agent_tree.commit> \
  -order <role>=<enrollment>,<enrollment> [-drain-first <pool>]
freesided routing show -db <root>/daemon/freeside.db
```

Order the role the exit contract's routing proof checks, such as the
implementer. A role left out, such as the specifier, runs on the lineup
and doesn't keep the ordered role off its route
([Route A Task To One Pool](../daemon/README.md#route-a-task-to-one-pool)).
Pass `-drain-first` only when the contract names an account; a `set`
without it clears one. Compare `show`'s orders, and its
`drain_first_account`, with the exit contract and record its `revision`. A mismatch, or `null`, stops the run
before the submit.

Submit the task from a second terminal once the deputy logs `ready for
submissions`:

```sh
freesided submit -db <root>/daemon/freeside.db \
  -project <project> -task /absolute/spec.md -policy /absolute/policy.json \
  -publication /absolute/publication.json -work-unit /absolute/work-unit.json
```

Submit prints its result as JSON. Its `task_id` is the `<task-id>` that
`freesided inspect task` takes below; its `run_id` names the implementation
run, which exists only once the specification is approved.

Each submission saves its identity and exact input bytes before it is sent.
Identical input in another submission creates separate work. If submit's
output is lost, its private journal is under
`<database>.submissions/<submission-id>.json`; resolve it with
`freesided submit --db <database> --retry-submission-id <submission-id>`.
This loads the saved inputs and never creates a replacement identity. Neither
the CLI nor the clients automatically resend unresolved submissions. A second
unfinished task for the same specification in the same project is refused;
the refusal names the first task and the commands that settle it.

If pairing has not finished before the startup code expires (the pairing
screen then says the code isn't valid or has expired), request a fresh code
as the deputy's OS user:

```sh
freesided pairing-code -state-dir <root>/daemon
```

Until the deputy serves, the command says it is still starting; rerun it
once the readiness line appears. Use the returned `api_url`, not the normal
installed service's endpoint. The
command prints a private code and its ten-minute expiry. Keep that output out
of shared logs and evidence; record a redacted mint/preview receipt and
successful client pairing instead. Renewal does not consume or create a
workflow attempt, restart the deputy, or authorize another submission. Any
campaign-specific minting budget still applies.

When a run has to show that a card's notification arrives, set the iPhone
up for it once it is paired and before that card opens. A newly paired
device's notifications switch is off, the daemon notifies a device only for
items opened after its switch went on, and a phone paired to a fresh root has
a topic it has never subscribed to (app/README.md, Phone Notifications). The
operator turns the iPhone's switch on, in Settings under Notifications, and
follows the steps shown below it: subscribe the ntfy app to the topic **Copy
Topic** copies. Then send a test notification, as the deputy's OS user:

```sh
freesided notify-test -state-dir <root>/daemon
```

It prints a line per paired device, ending `accepted by ntfy` or the failure
([Control Socket and Pairing Codes](../daemon/README.md#control-socket-and-pairing-codes)).
Acceptance is the provider's, so the operator confirms that the notice
arrived on the iPhone. Nothing on the Mac listens for ntfy, so its line
proves only that the provider accepted the notice. A phone can't send itself
one yet (#1959). The test goes to every paired device whatever its switch
says, so its arrival proves the channel and nothing about a card.

When no gate names a notification, skip the setup and the test and leave the
switch off: the card in the client is the proof, and the item records no
delivery to that device.

A standing root keeps the system-health items its earlier runs left open, and
a restart does not close them. The blocking ones hold the next run's first
admission with reason `blocking_system_health` until an operator resolves
them in a paired client: Settings > System Health, with the action the
finding's card offers (on run 117, More Actions > Resume Unattended
closed the run-116 `daemon_durable_stop` notice; Acknowledge only records,
and the item stays open). Advisory items never hold admission. Resolve them
once the clients are paired and before the first approval, then confirm
that the read's `admission_error` and `operator_stop` are `null` and no
item's `admission` is `holds`:

```sh
freesided inspect health -db <root>/daemon/freeside.db
```

A blocking item that no offered action closes keeps holding admission; stop
the run and report it rather than going on. A missed blocking item shows as
the run's hold reason `blocking_system_health`. A CLI-submitted task's
specification run already waits for admission, so the hold can show at once;
in client-target mode nothing waits until the operator composes a task.

**The task record is the proof of a run.** Read it while the deputy serves:

```sh
freesided inspect -db <root>/daemon/freeside.db
freesided inspect task -db <root>/daemon/freeside.db -task <task-id>
```

The first lists the tasks the daemon holds; the second prints one task's
timeline, runs, attention items, and publication outcome as versioned JSON
([Read A Task's Record](../daemon/README.md#read-a-tasks-record)). A published
run's outcome names the pull request of exactly the exported head. Each
attention item carries its per-device `deliveries`, so the record also shows
whether a card's notification reached each paired client whose notifications
are on. For one run's
derived supervision state, read
`freesided follow -db <root>/daemon/freeside.db -run <run-id> -snapshot`.

The record proves a run only when it holds together. `inspect task` exits 0
when a section or item fails its store check, so read the fields, not the
exit status. For the published run, check that:

- **Every read succeeded:** `task_error`, `timeline_error`, and `items_error`
  are `null`, no item carries an `error`, and the run's `errors` is empty.
- **The evidence holds:** `publication.evidence_snapshot_present` and
  `publication.outcome.evidence_eligible` are both `true`.
- **The heads agree:** `publication.export_head_sha` equals
  `publication.outcome.head_sha`.
- **The forge agrees:** `gh pr view <outcome.pr_number> --repo <outcome.repo>
  --json headRefOid,baseRefName` reports that head and `outcome.base_ref`.

A record that fails any check is a finding, not proof of the run.

### Walk Through, Merge, And Raise The Alerts

Once the run's `publication.outcome` is set, the run goes on in this order,
with the deputy still serving:

1. **The closure card, first.** Under the human closure gate, for a source
   issue in the managed repository, the pull request stays a draft until
   the card is decided
   ([The Publication File And Work-Unit Declaration](#the-publication-file-and-work-unit-declaration)),
   so nothing can merge ahead of it. Read
   `gh pr view <number> --repo <owner/repo> --json isDraft,body` before the
   decision and after it: afterwards the pull request has left draft and
   carries the final reference. The card itself is in the run's
   `closure_cards` in the task record: the one whose
   `merge.candidate_head_sha` is the outcome's `head_sha`, with its
   `decision` once the operator decides. While it is open,
   `freesided inspect proposals` lists it too
   ([Read A Task's Record](../daemon/README.md#read-a-tasks-record)).
2. **The walkthrough.** Fetch the run on each paired client and exercise the
   ready-card actions the run needs; in an exit run, the ones its contract
   lists. Record which actions ran, the task and run IDs, the endpoint, and
   the published head the record shows. Later actions can change the run, so
   an earlier read does not prove a later head. Health from the default
   service on port 7331 does not prove this run is still available at its
   paired endpoint.
3. **The stopped-daemon check.** Right before the merge, look on a paired Mac
   for the Stopped notice above the list, or an open `daemon_durable_stop`
   finding in Settings > System Health. A daemon that stopped itself records
   no completion, and the review-growth alert depends on that fact. The notice
   names the daemon, not a task, so the task record never shows it; `freesided
   inspect health` lists it among the root's open items.
4. **The merge.** The pull request merges; on real work in an exit run, the
   owner merges it.
5. **The completion fact.** Wait for the run's `publication.completion` in
   the task record and the resolved ready item. The daemon records the fact
   against the task's work-unit declaration: the one submitted with a CLI
   task, or the one it wrote for a client-composed task.
6. **The alerts.** Raise each alert the exit contract triggers
   synthetically, with the deputy's build and the implementation run's id,
   in the order of the `raise-item` command block in
   [Operational Commands](../daemon/README.md#operational-commands). This
   is the only point where all three work: `review-growth` is refused until
   the completion fact is recorded, and ending the deputy stops its daemon.
   Each command prints the raised item's ID and type. A run-bound item
   (`held-work`, `review-growth`) shows in `inspect task`'s `items[]`, with
   a `deliveries` entry for each paired device whose notifications are on.
   The `stall` notice names the daemon, not a run, so it shows in
   `freesided inspect health` and not in the task record. In the clients,
   `stall` and `held-work` are system-health findings and show in Settings >
   System Health, never in the inbox; the review card shows in the inbox.
   A refusal (a daemon that is not `ephemeral`, no
   daemon, a run with no completion) is a finding, not something to work
   around.
7. **The record checks** above, on the final task record.
8. **The end.** [Complete Deliberately](#complete-deliberately). If the
   deputy died first, start it again on the same root rather than a fresh
   one: it runs startup recovery on that root
   ([Recover An Interrupted Deputy](#recover-an-interrupted-deputy)), and a
   fresh root would not hold this run's evidence.

## The Inputs And What Refuses Them

One table per mode. Each row names the input, where it lives, and the check
that refuses it, so a missing input fails at a known point instead of during
the run. The daemon guide's settings table
([Run An Unreleased Build With The Deputy](../daemon/README.md#run-an-unreleased-build-with-the-deputy))
is the authority for the settings, and it changes. The pre-spend record's
`inputs` checks apply `submit`'s refusals to the files
([Run The Pre-Spend Checks Before A Launch](../daemon/README.md#run-the-pre-spend-checks-before-a-launch)),
and a real-configuration rehearsal runs the `inputs` `submission` check on
the real template's files with `freesided check-submission`
([Rehearse Before The Real Run](#rehearse-before-the-real-run)).

**CLI mode.**

| Input | Where it lives | What refuses it |
| --- | --- | --- |
| Settings, every key | `<root>/daemon/settings.json`, mode `0600`: prompt packages from the approved default-branch commit, the approved recipe digest | `freesided settings import`, `freesided auth prepare`, and `freesided prelaunch`: a missing, unknown, or repeated key (`requireEveryKey`, `daemon/cmd/freesided/deputy_settings.go`), a relative path, an invalid prompt package. A stale package passes every check; only the person preparing the run catches it (run-70 lost its publication to one). |
| Execution mode backend | The settings' `repository.execution_mode`, `cordon`, and `execution_host_launcher` | `freesided prelaunch`'s `settings` check and `freesided settings import` / stored-execution host checks when the mode is unset or `cordoned` and neither `cordon` nor `execution_host_launcher` is set. Set `execution_mode` to `ward` or configure a backend; a configured backend's conformance proof is still checked at start. |
| Project | `submit -project`: the settings' `repository.project`, the managed repository's name with no run suffix | `freesided submit`, which requires it; composition preflight refuses a project the launch does not admit |
| Specification | `submit -task`: a file holding exactly the target's bare canonical issue URL, or a specification file | `freesided submit`, which requires it |
| Policy | `submit -policy`: the base policy keys, including `paths`, `research.allowlist`, and `gates.spec_approval` (the Workflow pane's six keys resolve from the store's layers) | `freesided submit`, which validates the keys and the specification policy (`specify.ParsePolicy`, `daemon/internal/specify/policy.go`) |
| Publication | `submit -publication`: for a bare-URL target, the client record with `source_issue` set to that same URL ([The Publication File And Work-Unit Declaration](#the-publication-file-and-work-unit-declaration)) | Composition preflight and `freesided submit` (`submittedSourceReference`, `daemon/cmd/freesided/submit.go`) |
| Work-unit declaration | `submit -work-unit`: at least `{"completion_criterion": "bound_pr_merged"}` | Composition preflight and `freesided submit` (`errWorkUnitRequired`, same file). A task accepted without one never records completion (#1931). |
| Writer lineup | The settings' `writers.*` and `judgment.*` keys, chosen under [Choose The Real Run's Writers](#choose-the-real-runs-writers) | The lineup probe, for a model the pinned CLIs don't serve, except the escalated specifier's (#3037). Nothing refuses a weak choice. |

A target in the managed repository becomes the pull request's closing
reference; one in another repository is linked and stays open.

**Client-target mode.** The settings and the seed's `submit` inputs are the
CLI-mode rows, for the visibility seed on a fresh root
([The Visibility Seed](#the-visibility-seed)). Two rows are added:

| Input | Where it lives | What refuses it |
| --- | --- | --- |
| Manual-submission file | `manual_submission_config` in the settings, the JSON in the daemon guide ([Configure Client Task Submission](../daemon/README.md#configure-client-task-submission)) | `freesided settings import` and the deputy's stored-settings loader. A file with an empty `projects` array starts but accepts no client submission. |
| Composer source text | The pairing checkpoint list, which the exit run writes and the operator types | Nothing: `Please handle <URL>.` creates valid work with no saved source reference (#1928). When the contract requires source-issue closure, write the bare canonical issue URL, with no prose or trailing punctuation. |

### Choose The Real Run's Writers

The real run's writer and judgment models and efforts are chosen for this
run and named in the go-ahead, never inherited (#3024). Decision records:
`devlog/2026-11-10-1639-exit-run-real-lineup.md`,
`devlog/2026-11-10-1758-escalated-specifier-default.md`, and for the current
default and reviewer `devlog/2026-11-16-1500-real-run-lineup-high.md`.

- **The tracker's lineup, when the owner pinned one.** The tracker's Exit
  section or its exit-proof unit names it; use it as written.
- **Otherwise, the default lineup:**

  | Key | Real-run value |
  | --- | --- |
  | `writers.specifier`, `writers.implementer`, `writers.remediator` | `claude-opus-5-5` at `high` |
  | `writers.specifier_escalated` | `claude-fable-5-1` at `high` |
  | `judgment.model`, `judgment.effort` | `claude-opus-5-5` at `medium` |

  The escalated specifier runs only on a task the triager escalates; the
  specifier runs the rest
  ([Subscription-Backed Daemon Judgments](../daemon/README.md#subscription-backed-daemon-judgments)).
  The triager is a judgment role, and a triager that can't run escalates
  every task, so keep judgments on (the `judgment` settings set) when the
  escalated specifier is.

  Writer roles on one model and effort share one agent
  (`devlog/2026-10-22-1346-rehearsal-real-models.md`), so a `--task-line`
  the tracker names may need a role on its own model or effort; the
  tracker's lineup then sets it.
- **Review: `gpt-6.1-sol` at `high`, set at onboarding.** The reviewer runs
  the Codex harness (`agent_tree.review_harness` `codex_cli` or absent,
  `review.auth_mode` `subscription`). `review.model` and `review.effort`
  feed the review configuration digest the project's onboarding approved,
  so a run can't change them on its own: a project onboarded with another
  reviewer keeps it until a fresh onboarding review approves this one, and
  the go-ahead names the reviewer the run actually has.
- **Never copied, never the fixture's.** Don't take the lineup from an
  earlier root's settings: Wave 9's real root did, and a real pull request
  was written by Haiku at `low` without anyone choosing it (#3024). The
  fixture table in [Rehearse Before The Real Run](#rehearse-before-the-real-run)
  never applies to the real run.
- **What checks it.** The lineup probe
  ([Probe The Lineup Before A Run](../daemon/README.md#probe-the-lineup-before-a-run))
  refuses a model the pinned CLIs don't serve, except the escalated
  specifier's, which it doesn't launch yet (#3037). Nothing refuses a weak
  choice; the go-ahead is where the owner sees it.
- **A new lineup is a new tree.** The emitted agent tree depends on each
  writer role's model and effort, and on judgment's when the run has
  subscription judgments on, so a lineup that differs from the one the
  root's `agent_tree.commit` was adopted with needs a new adoption
  ([The First Start](#the-first-start)).

## Rehearse Before The Real Run

An exit run starts with a real-configuration rehearsal and a fixture pass.
In the fixture pass, the real run's daemon runs the whole
pipeline once, unattended, on Freeside's fixture repository and its
canonical issue, so a launch, input, publication, completion, or alert
problem shows up before the operator is involved. The pass proves the
build's workflow, not the real project's settings, models, images, or trust
profile; preflight checks those against the real project (#2222, #2208).
The exit-run skill (`.claude/skills/exit-run/SKILL.md`, Rehearse Before The
Operator) says when a pass counts; this section is the procedure. Decision
record: `devlog/2026-10-23-1321-fixture-pass.md`.

**The real configuration.** The fixture pass uses other models, images,
and trust settings by design, so a defect in the real run's own
configuration reaches the operator unless something rehearses it first:
on the #2382 rerun and the 2026-11-26 #3208 attempt, root-only and
`HOME`-dependent tests in the verification recipe (#3543, #3546, #3576)
and the `auth add` probe stall (#3718) could all have been found without
the operator. Before the operator is booked, run

```sh
bash scripts/exit-root.sh --rehearse --pass <label> --template <real-run template> --build <sha> <name>
```

on the SHA the fixture pass and the real run use, with the real run's
template. On a new root it fetches the template's `repository.base_ref`,
builds `freesided` and `freeside-project-image` at `<sha>`, checks the
submit inputs (below), checks the reviewer's credential (below), reads
`.freeside/verify.json` at the fetched tip, and builds the project image
with the same builder `freesided onboard -approve` runs, which runs the
recipe's `project_image` commands that don't ask for history in the image
as root. It then renders the root's settings
with that image as `images.agent` and runs `freesided probe-lineup` with
the real writer, reviewer, and judgment lineup and no rig token. A writer
call copies the setup token into a probe container and exports it. The
rehearsal's root is new and has no host token entry, so the token comes from
the writer's credential volume; a writer enrolled only on the host
(`auth add -client claude_code`) has no volume, and the probe refuses it.
Stdout carries `root=`, `image=`,
`image_source=reused` or `image_source=built` (see **Image reuse**),
`probe=` (the path of `lineup-probe.json`), and `rehearsal=passed` last;
it exits 0 only when the build and the probe both pass, and 1 when either
fails, with the failure's log tail.

**The submit inputs.** The rehearsal renders the template's `task.md`,
`policy.json`, `publication.json` (with the machine file's
`exit_root.commit_author`), and `work-unit.json` under `<root>/inputs`, the
files the installed-prod proof submits, and checks them first with
`freesided check-submission` (#4004). The installed-prod proof submits with
no prelaunch, so without this check `submit` first sees the real template
after the operator's checkpoint, as the #3208 attempt's policy, which
lacked `specification.max_iterations` and `budgets.stage_active_time`,
showed. The check is prelaunch's `inputs` `submission` check alone: what
`submit` refuses of a new submission before it saves anything, and also the
policy's `paths` against the rendered settings'
`repository.allowed_paths`, which `submit` leaves to admission. A refusal
exits 2 with the check's evidence and fix in
`<root>/logs/check-submission.err`, before the reviewer check, the image
build, and the probe, so it spends no attempt: correct the template or the
machine file, then rehearse again on a new root. A build whose source has
no `check-submission` verb can't be rehearsed and exits 1 before the check.

**The reviewer's credential.** A Codex reviewer's checks run before the
image build, so neither stop spends the attempt the build costs (#3967).
A reviewer whose `review.auth_snapshot` doesn't exist stops with
`approval=codex_enrollment` and exit 3, as the other passes do. A reviewer
whose access token has less than an hour left, checked by `freesided
probe-lineup -review-credential-only`, stops with `approval=codex_renewal`
and exit 3. Its `renew-codex` command leaves `<root>` and
`<approved_recipe>` to fill in, because the rehearsal root never enrolled
the reviewer: they are the root whose database did (an earlier rehearsal
root, when the reviewer was enrolled from a rehearsal's
`approval=codex_enrollment` stop) and that root's `approved_recipe`. Any
other failure of the check, such as an input root that isn't private,
exits 1 before the build with its log tail. Renew as
[Recover Expired Reviewer Credentials](#recover-expired-reviewer-credentials)
says, then rehearse again on a new root. An hour covers a long build and
the probe's own ten-minute floor, which still refuses a token that aged
during the build.

- **The machine key.** The build pushes into its own loopback registry,
  `exit_root.rehearsal.local_registry_port` in the machine file, so it
  never pushes into the registry the real roots' images come from. The
  script refuses (exit 2) a machine file without it, or with it equal to a
  `-local-registry-port` in `onboard_args`. The builder gets only the image
  flags from `onboard_args` (`-base-image`, `-base-build-ref`, `-dns`,
  `-build-proxy`, `-image-name`, `-go-module-dir`, `-swift-package-dir`,
  `-ref-tag`, `-git`, `-container`, `-temp-dir`); no App flag and no
  `-registry` reaches it.
- **What it never touches.** It runs no `onboard`, `prelaunch`, `deputy`,
  `submit`, `routing`, `set-pool-limit`, or `auth add`, holds no new setup
  token, and reads and writes nothing under the `prod` root. It uses the
  writer volume and review snapshot the machine file already names for
  fixture passes; the probe reads the token inside its container. Its root
  is single-use: a rerun names a new root, and no deputy pass resumes it.
- **Image reuse.** A full image build and its offline proof take about 27
  minutes, so a retry reuses an image an earlier rehearsal on this host
  built when it still serves the tip, and still probes the lineup on it.
  Rehearsal images are recorded in a catalog beside the roots,
  `<roots_dir>/.rehearsal-images/<fingerprint>/freeside.db`, never in
  `prod`'s database or onboarding's registry. The fingerprint hashes the
  tree at `<sha>` of the builder and proof sources
  (`daemon/internal/projectimage/`, `daemon/cmd/freeside-project-image/`,
  `daemon/internal/verify/`, `daemon/internal/ward/verification_room.go`,
  `daemon/internal/domain/project_image.go`, and `images/`) and the
  database's migrations (`daemon/migrations/`), so a build whose builder
  or migration history differs starts an empty catalog and builds fresh.
  The
  newest recorded image is reused only when, as onboarding reuses an
  admitted image, it was built for the same repository, recipe, base
  image, toolchain directories, and registry destination by this
  builder's toolchain and preparation sources; the tip's dependency
  manifests and `.freeside/verify.json` match what it baked; and the local
  container store still holds it at its recorded digest. Otherwise
  `freeside-project-image` logs why to `logs/project-image.err`, tries the
  next older image, and builds when none serves. `--rebuild-image` skips
  reuse and always builds, recording the result in the same catalog.
  Rehearsals with the same builder sources share the catalog's database
  even when they run at once; SQLite orders their writes and the builder
  turn their builds, though two that create a new catalog at the same
  moment can race, and the one that fails is rerun. A reused image's
  recipe proof ran at the commit it was built at, not at the tip, so
  `image_source=reused` means the tip's recipe wasn't proven again; use
  `--rebuild-image` when that proof is the point. The root name
  `.rehearsal-images` is refused, and nothing prunes old catalogs or
  registry images.
- **Its limits.** The builder has no token source, so it clones the
  repository anonymously and a private repository's build fails; that
  project's recipe is proven at onboarding as before. It screens the SHA
  before booking and isn't a proof at the run's tip: when `main` moves
  before the real root onboards, onboarding's recipe proof checks the new
  tip at preflight.

The rehearsal's evidence outlives a moved `main` by surface: the image and
its recipe proof, the lineup probe, and each `macos_host` command each lapse
on their own. `bash scripts/runtime-diff.sh --surfaces <record sha> <run
sha>` reports which surfaces a change reaches, without building anything:
`image: changed` with each builder, recipe, or manifest path it touched, and
a `macos: rerun` line for each `macos_host` command whose selector a changed
path matches. A `daemon/` change outside the image's sources and the files
the `app` commands select leaves the image alone and reruns only
`convergence run`. The exit-run skill (Prepare Without The Owner, When it
lapses) owns the rules.

The exit-run skill (Prepare Without The Owner) says who runs it for a
proof, an owner-run proof such as #3208 included, how many attempts it may
take, what a failure stops, and how it is recorded.

**Headroom.** The rehearsal's VMs run outside `prod`'s memory budget, so
check the host right before each rehearsal. Run it only when the `memory`
section of `python3 -I scripts/read-host.py` shows both:

- `pressure_level` is exactly 1 (normal), the test the daemon's own
  pressure hold makes (`daemon/internal/cordon/memory_pressure_darwin.go`).
- `physical_bytes` × `free_percent` / 100 is at least **5888 MiB
  (6,174,015,488 bytes)**.

The figure is the most the rehearsal's VMs can hold at once:

| VM | MiB, with 256 MiB overhead | Source |
| --- | --- | --- |
| Image builder | 2048 + 256 | `BuilderSize`, `daemon/internal/projectimage/builder_vm.go:24` (a stand-in; below) |
| Loopback registry | 1024 + 256 | `RegistrySize`, `daemon/internal/projectimage/builder_vm.go:29` |
| One proof container | 2048 + 256 | `proofSize`, `daemon/internal/projectimage/apple.go:461` |

Proofs run one at a time (`proveOffline` and `proveRecipe`,
`daemon/internal/projectimage/builder.go`), and the lineup probe's
containers run one at a time after the build, at `DefaultLaunchSize` for a
review, 1024 MiB (`daemon/internal/ward/lineup_probe.go:459`), which is
less than a proof's. The overhead is the value recorded for Apple
`container` 1.1.0 (`vmOverheadMiB`, `daemon/internal/runnerio/sizes.go`);
with another version, use its own entry there, and with no entry the figure
isn't known and the check fails.

It is an upper bound on one assumption: `freeside-project-image` doesn't
set `ManageBuilder`
(`daemon/internal/projectimage/builder.go:168`), so `container build`
starts the builder VM at the runtime's own default, which no source line
names. `BuilderSize` stands in for it. When `container builder status`
shows a builder running with more memory than that, add the difference. A
builder or registry already running has some of its memory out of the free
figure already, which only makes the check stricter. The check is a
reading at one moment and reserves nothing: an executing `prod` can still
start a launch after it.
The commands below run on the host, in no VM, and aren't in the figure.

**The commands the image leaves out.** The image build runs no
`macos_host` command and no command with `"history": true`. List them from
the recipe the rehearsal read:

```sh
jq -r '.commands[] | objects | select(.room == "macos_host" or .history) | (if .history then "history: " else "" end) + (.argv | @sh)' <root>/rehearsal/verify.json
```

Each line is one command, quoted for the shell. A history command has no
candidate to read before the run. Run each of the others on the host, its
line pasted as `<argv>`, from a fresh archive of the tip the rehearsal fetched
(`building the project image at <tip>` in its output), where `<checkout>`
is the repository checkout the machine file names. The archive goes in a
directory named `workspace` inside a new directory, because a command can
write beside its workspace (`APP_MACVERIFY=1` makes `scripts/check.sh` use
`../derived-data` and `../source-packages`):

```sh
job=$(mktemp -d) && mkdir "$job/workspace" "$job/home" "$job/tmp" &&
  git -C <checkout> archive -o "$job/tip.tar" <tip> &&
  tar -xf "$job/tip.tar" -C "$job/workspace" &&
  (cd "$job/workspace" && env -i HOME="$job/home" TMPDIR="$job/tmp" LC_ALL=C \
    PATH="$(go env GOROOT)/bin:/usr/bin:/bin:/usr/sbin:/sbin" <argv>)
```

The environment is the slot's (`commandEnv`,
`daemon/internal/macverify/room.go`) as far as a host without the slot has
it, so the command inherits none of the session's variables. A slot also
sets `FREESIDE_VERIFY_PORTS` and the Go cache's variables, and seeds
`../source-packages`. Go is online here and offline in a slot, so a pass
doesn't show that the slot's Go cache holds what the command needs. Use a new
directory for each command, and never a candidate or a pull request head: the
command runs as the session's own account, outside the executor's slot, with
that account's files and network. When the proof's
settings carry `macos_verification`, also check the install, read-only and
from the pinned build, with the flags the settings give (`-slots` is a
count, and `-slot-prefix` is the slot names without their number) and any
other flag the install was made with, since the check otherwise compares
with the defaults:

```sh
<root>/builds/<sha>/freesided macverify check -root <root setting> -slots <count> -slot-prefix <prefix> -port-base <port_base>
```

**Root and build.** Use a fresh root and a `freesided` built from a clean
checkout of the SHA the real run will use, with the version flag in
[Start And Verify](#start-and-verify): a plain `go build` fails preflight's
`daemon_build` check. A real run may start from a newer tip than its pass
only when `bash scripts/runtime-diff.sh <pass-sha> <run-sha>` exits 0 (both
SHAs build the same `freesided`, and the diff touches no image, `prompts/`,
or `policy/` source) and the run record names both SHAs and the verdict;
otherwise the pass runs again on the new tip. This rule governs the fixture
pass only; the ready record lapses by surface, as **The real configuration**
says.

**The fixture.** The repository is `freeasinbird/freeside-review-challenge`
(private) and its canonical issue is
[freeasinbird/freeside-review-challenge#2](https://github.com/freeasinbird/freeside-review-challenge/issues/2),
a small change sized for a clean review: a review finding or a closure gate
opens a card only a person can answer, and that stops the pass. The `prod`
GitHub App is installed there. The daemon reads the private issue with a
read-only installation token for that repository, so the policy file's
`research.allowlist` must include `https://api.github.com` ([Configure
Client Task Submission](../daemon/README.md#configure-client-task-submission)).

Reset the fixture before every pass, before its onboarding, so every pass
starts from the same commit and issue and a pass on one build compares with
the pass on the last. From a clone of the fixture:

```sh
git push --force origin fixture-baseline:main
gh issue reopen 2 --repo freeasinbird/freeside-review-challenge
git ls-remote --heads origin
```

`git ls-remote` lists `main` and any branch an earlier pass left behind. A
leftover branch doesn't block the next pass, which publishes on a branch of
its own (**Inputs**). Deleting one with `git push origin --delete <branch>`
is optional tidying: it leaves the branch's merged pull request in place,
and nothing can delete that. The force-push works because the repository has
no branch protection (a private repository on a free plan allows none); if
it ever gains protection, the reset needs a bypass. Because the reset
discards each pass's merge, the fixture's `AGENTS.md` lets the pass merge its
pull request.

**Settings.** The fixture has settings of its own, fixed here and never
derived from a real run's. Their source is
`scripts/exit-root/passes/fixture/settings.json`, which `scripts/exit-root.sh`
renders onto each fixture root; the table gives each value's reason, and a
change to one changes both:

| Key | Fixture value |
| --- | --- |
| `repository.repo` | `freeasinbird/freeside-review-challenge` |
| `repository.repository_id` | `1363494422` |
| `repository.base_ref` | `main` |
| `repository.base_sha` | The `fixture-baseline` commit (`git ls-remote origin fixture-baseline`), as the base the pass requires: the script fetches `main` into the fixture clone and refuses (exit 2) when its tip isn't that commit, which means the fixture wasn't reset. The rendered settings carry the fetched tip (step 3 below) |
| `repository.allowed_paths` | `src/**`, `test/**`, `README.md` |
| `repository.checkout` | A clone of the fixture of its own |
| `repository.project` | `fixture` |
| `repository.execution_mode` | `ward`: the fixture's root configures no cordon, and a writer in the default cordoned mode would hold under `backend_not_conformant` after specification; ward mode runs the implementer and remediator in the fixture's project image (`images.agent`), where the specifier already runs |
| `listen`, `seed_root` | Of its own |
| `manual_submission_config` | `""` |
| `writers.specifier`, `writers.implementer`, `writers.remediator` | `claude-haiku-5-5` at `low` |
| `writers.specifier_escalated` | Absent, or a model and effort that differ from `writers.specifier` |
| `review.model`, `review.effort` | `gpt-6-luna` at `low` |
| `review.auth_mode` | `subscription` |
| `agent_tree.review_harness` | `codex_cli`, or absent |
| `judgment.model`, `judgment.effort` | `claude-haiku-5-5` at `low`, with the pinned `claude_bin` and `claude_sha256` |
| `images.agent`, `approved_recipe` | From the fixture's onboarding on this root (below) |
| `agent_tree.commit` | The fixture tree's commit (below) |

These are the cheapest models expected to complete the workflow; onboarding
step 6 below checks that the pinned CLIs serve them. `gpt-6-luna` is the
affordable listed model in the pinned Codex CLI's bundled catalog
(`codex debug models --bundled` in the review image). A role that is
refused, or can't complete the fixture's issue at these values, is a pass
finding: move it up one tier and change this table and the settings file
with the pass. Every other key is machine-bound (paths, identities, cost
owners, dated inputs, `prod.*`, the build's `images.exporter` and
`images.review`) and comes from [Start And Verify](#start-and-verify), as for
any root; the command reads them from the operator's machine file
(`scripts/exit-root/machine.example.json` shows its shape) and refuses a key
that file and the pass both set. Keep
`review.instructions`, `judgment.publication_author_prompt`, and
`timeouts.*` the same from pass to pass: a pass that changes one isn't
comparable with the last.

The fixture's models and efforts make a tree of its own. The command adopts
it through `freesided auth prepare` ([The First Start](#the-first-start)) and
commits it on branch `exit-root/fixture` of the agent-tree checkout, leaving
the checkout's own branch and working tree alone; later passes reuse that
commit until an adoption input changes, such as a build whose prompt packages
changed, which `auth prepare` detects and re-emits. Then the command commits
the new patch.

**Onboard the fixture.** The fresh root starts with an empty database, so
every pass onboards the fixture, and the onboarding takes the fixture's own
review configuration digest. Reset the fixture first (above), then, from a
checkout of the repository:

```sh
bash scripts/exit-root.sh --pass fixture --build <sha> <name>
```

It makes `<roots_dir>/<name>`, builds a stamped `freesided` from a clean
tree of `<sha>`, writes the settings at mode 0600, adopts the fixture tree,
and runs the onboarding review, stopping with exit 3 and an `approval=` line
at each step only the operator can take. Rerun the same command after each
one; it resumes where it stopped. In order:

1. **Reviewer enrollment, when the review store doesn't exist.** Before
   the first start, a Codex reviewer whose `review.auth_snapshot` doesn't
   exist stops the run with `approval=codex_enrollment:` and the commands
   [Enroll The Reviewer Before The First Start](#enroll-the-reviewer-before-the-first-start)
   gives, filled in from the settings: `codex login` into a fresh
   `<root>/codex-login`, then `enroll-codex` against the root's database.
   `codex login` is interactive, so run them yourself, then rerun. Enroll
   once per machine: later roots use the same store and don't stop here.
   Don't enroll it again from another root, which replaces the store every
   root on the machine reads.
2. **Installation, until the fixture is trusted in `prod`'s App authority.**
   The review opens an installation intent and prints its URL; complete the
   installation and rerun. The script passes `-resume` on every later
   onboarding call. An intent expires (the daemon guide's `freesided
   onboard` steps, under Renew A Codex Subscription Credential in
   daemon/README.md); the review prints the expiry. After it, the failed
   review says to rerun the script with `--replace-intent`, which opens a
   new intent with a new approval digest; complete the installation and
   rerun as usual. The intent belongs to the App, so finish one root's installation before another root's onboarding starts:
   a new root's first call doesn't pass `-resume`.
3. **The onboarding approval.** The `approval=` line is the full `freesided
   onboard ... -approve <approval_digest>` command, after a fetch of
   `repository.base_ref` into the repository checkout. Read the review in
   `<root>/daemon/onboard-review.json`, then run that command yourself; it
   writes `<root>/daemon/onboard-approved.json`. The approval stays the
   operator's: the script never passes `-approve`. A re-review that changes
   nothing the active approval trusts, such as one after a source-only
   merge moved the base, completes without the approval command:
   `freesided onboard` carries the approval forward, and the script writes
   its output to `onboard-approved.json` and goes on. When the approval
   command fails, rerun the script: it sees the incomplete
   `onboard-approved.json` and reviews again, because a build that failed
   after the approval promoted the installation leaves a new approval
   digest to review.

   Every run first fetches `repository.base_ref` from the repository
   checkout's `origin` (so that checkout needs an `origin` that reaches the
   repository) and renders the tip it fetched as `repository.base_sha`, so
   the deputy follows `main` with no fetch or re-pin by hand. A failed
   fetch stops the run with git's error (exit 1) before anything is
   created. Every review runs at the base ref's tip, because `freesided
   onboard` refuses a `-commit` that isn't the live tip, so the script
   fetches again just before it runs the review, with no deputy start in
   between, and renders that tip. `main` moving on its own asks for no
   review and starts no deputy; a change to the review configuration
   digest or the template's `repository.base_sha` asks for a new review,
   which runs before any deputy start. If a merge lands in the seconds
   between the fetch and the review, the review is refused, the root keeps
   its completed approval, and a rerun reviews the new tip at once. The
   approval needn't race `main`: when the tip moved while you read the
   review, the approval applies at the new tip if nothing it covers (the
   workflows, the recipe, the installation, the flags) changed there. If
   something did change, the approval command fails, prints what changed,
   and a rerun of the script reviews the new tip.
4. **Ready.** The next rerun takes `images.agent` and `approved_recipe` from
   the approving run, keeps a replaced recipe in `retained_recipes` so the
   root's earlier evidence still reads, applies the pass's routing and pool
   limits, runs
   `freesided probe-lineup -root <root>`
   ([Probe The Lineup Before A Run](../daemon/README.md#probe-the-lineup-before-a-run))
   so a model the pinned CLIs refuse fails for the cost of one short call
   per role, not partway through the pass, and requires `freesided
   prelaunch -no-live` to pass. Before the routing and the probe, while
   prelaunch says no recorded image serves the rendered tip, it stops with
   exit 1 and no `submit=` line, because a submit would hold under
   `image_upkeep_pending`: start the deputy (`freesided deputy -root <root>
   -listen <host:port> -prod-daemon <path> -memory-budget-mib <MiB>`), let its image upkeep record
   the tip's image, stop it, and rerun. Otherwise it exits 0 and prints
   `root=`, `api_url=`, `client=`, `submit=` (the exact `freesided submit`
   command for the pass's inputs), and `ready:` (the exact `freesided deputy`
   command). Start the deputy,
   attach the client, then run that `submit=` command from a second terminal once the
   deputy logs `ready for submissions`. The command waits only while the
   deputy is still starting, until it serves, not until its project's
   readiness is evaluated, so one sent earlier can be refused as not yet
   evaluated; retry it with `--retry-submission-id` under the same identity.

`freesided auth prepare` (with `-create` on a fresh root) records the
identities, adopts the agent tree, and emits the `review_configuration_digest`
that onboarding takes, and `freesided settings import -update` plus
`settings set` for `execution` and `enabled` populates the root's stored
settings without starting a deputy; until
onboarding completes, settings carry the machine file's placeholder image and
recipe.
A rerun with a new `--build` rebuilds, re-adopts, and updates stored settings
on the same root, database, and port, which suits iterating on a build, but a
pass counts only on a fresh root: give each counted pass a new `<name>`.
Reruns also keep the root current on their own: one after an enrollment (such
as `freesided enroll-codex`) reruns `auth prepare` to re-adopt the tree, one
after the review configuration digest or the template's `repository.base_sha`
moves runs the onboarding review again at the base ref's tip and stops for its
approval unless that review carried the approval forward, and one after a newer
approval pins that approval's image and recipe and updates stored settings.
One after `main` moved renders the new tip with no review and no deputy start.
A root onboarded before the script recorded what its review bound reviews
again once. Exit 2 is a refusal (a supervised path, a root another pass made,
a setting both files set, a fetched tip other than the template's required
`repository.base_sha`) and exit 1 any other failure, including a failed fetch
and a tip no recorded image serves yet; the script's header lists every step
and refusal.

**Inputs.** The task file holds the canonical issue's bare URL, and the
publication file names that URL in `source_issue`
([The Publication File And Work-Unit Declaration](#the-publication-file-and-work-unit-declaration)).
The publication file declares no `branch`, so the publisher derives a
`freeside/publish/<digest>` branch from each run's identity and no two passes
share one. A declared branch would be reused by every pass, and the publisher
counts a pull request of any state on it: once one pass's pull request merged
there, every later pass would hold at publication with `external_conflict`
(#2339).
The work-unit declaration is `{"completion_criterion": "bound_pr_merged"}`.
The policy file names the settings' `allowed_paths` in `paths`, includes
`https://api.github.com` in `research.allowlist`, and sets
`gates.spec_approval` to `false`. It omits `gates.source_issue_closure`, which
the Workflow pane decides. With no layer set, its default (`false`) applies,
so neither a specification nor a closure card waits for a person. These are the
CLI-mode rows of [The Inputs And What Refuses Them](#the-inputs-and-what-refuses-them),
so the pass exercises each of them. It leaves `manual_submission_config`
empty, so in client-target mode the real run's deputy start is the first
check of that file. The pass submits no `--task-line`: a real run's lines name agents in the real
project's tree, not the fixture's. `submit` checks only a line's shape, so
until the readiness walk (#2222) checks the real lines before spend, a line
the real tree can't honor is first refused at the real run's admission.

**Run it.** Start the deputy and submit as in [Start And Verify](#start-and-verify),
on the fixture root with `-project fixture`. Follow the task with `freesided
inspect task` at each change of its `as_of_revision` until the run's
`publication.outcome` is set. Merge the pull request in the fixture, wait for
the run's `publication.completion`, and raise the alerts the exit contract
triggers synthetically with `freesided raise-item`
([Walk Through, Merge, And Raise The Alerts](#walk-through-merge-and-raise-the-alerts)).
With no paired client on the fixture root, the record shows each run-bound
item but no `deliveries`: the pass proves the daemon side only, and the
`stall` item's proof is its ID among `freesided inspect health`'s open items.

On this private fixture, both publication author sites fall back until the
publisher can read a private repository's source issue (#2360). The pull
request then carries `Refs #2` and the unauthored body, not `Closes #2` and
authored prose, and the run's `closure.fallback_cause` in `inspect task`
reads `resolve author input failed: read source issue text`. That is
expected and doesn't fail the pass.

**End it before the real run.** Apply the four record checks above, then end
the deputy with Ctrl-C ([Complete Deliberately](#complete-deliberately)). It
must exit 0, releasing the App-authority writer lock before the real run starts
on its own root.

**A seeded pass.** A gate whose real condition would spend real allowance,
or can't be produced on demand, is proved on a pass that seeds or injects
the condition. It proves what the daemon does once the condition holds, not
that the provider produces it. Two kinds of mechanism exist:

- **An exhausted window.** `bash scripts/exit-root.sh --pass
  seeded-routing --build <sha> <name>` stands up a fixture root onboarded
  as above with the machine file's second writer enrolled, the routing order
  set, and one execution per pool (`scripts/exit-root/passes/seeded-routing/pass.json`,
  which lists every difference from the fixture pass). Its `next=` line is
  the `freesided auth seed-exhausted` command for the first-ranked
  enrollment's pool
  ([Seed An Exhausted Window For An Exit Run](../daemon/README.md#seed-an-exhausted-window-for-an-exit-run));
  fill in a future reset, run it, then submit promptly: the pool's next
  collection replaces the seeded reading. The proof is the task line's `passed_over` in `freesided inspect
  task`.
- **A scripted refusal.** No command injects a refusal into a deputy pass; a
  scenario plays one on the production engine composition with no model,
  container, or GitHub ([Run A Scenario](../daemon/README.md#run-a-scenario)
  lists each scenario and what it plays). For the park, run `bash
  scripts/exit-root.sh --pass scenario:quota-park --build <sha> <name>`,
  which starts a live `quota-park` instance on the run's build; its
  specification waits for an
  approval before the implementation attempt the provider refuses. The
  proof is the first run's failed terminal with cause `quota` and the
  second run's `quota_window_exhausted` hold, read while the task is
  parked, and the second run starting at the reset. The park lasts two
  minutes from the refusal, so for a check on a device the operator watches
  the task from its specification approval on.

A seeded pass that the operator checks on a device runs after
[Prepare The Operator's Devices](#prepare-the-operators-devices) and stays
up until they have. Pair the clients to its daemon as in
[Start And Verify](#start-and-verify), at the `api_url` the command prints:
it listens on the machine file's `listen_host`, such as the Mac's Tailscale
address, on a port no other root claims, so the iPhone can reach it. A
scenario pass runs the build's own `scripts/dev-instance.sh` with `--root`
and `--listen`, so its build must include both flags. The exit-run skill (A Seeded Pass) says when a seed may ride the
fixture pass, when it needs a pass of its own, and who approves the
scenario's specification.

## Prepare The Operator's Devices

After the fixture pass and before the real run's deputy starts, the
operator's devices need what this list names. Each item says how to check it
and how to fix it. The app's commands are the operator's to run, unless
the owner delegated `prod`'s lifecycle commands for the run, when the
proof session runs the ones the delegation covers
([plan §10](plan.md#environments-prod-dev-and-ephemeral)).

- **`prod` runs without execution** from an installed app that includes
  #2080, and the App authority lives in its directories. `freesided
  execution status` reports `"executes":false` once the pause has released
  ([Pause Execution For A Deputy Run](../daemon/README.md#pause-execution-for-a-deputy-run)).
  Confirm it runs with the app's
  `daemon status` command in [Start And Verify](#start-and-verify): a
  stopped `prod` passes preflight's `prod_execution` check, so only that
  read catches it. Leave it running; the deputy never stops or restarts it.
  On failure, run the app's `daemon start` (app/README.md, Control The
  Supervised Daemon From A Command), or install the current app when the
  installed one predates #2080.
- **Each client the run uses comes from its tip.** The exit contract says
  which devices a run asks for, one, both, or none (the exit-run skill,
  Derive the Exit Contract). Rebuild and install the client on each, the Mac
  or the physical iPhone, from the commit the run uses
  (app/README.md, Installing the Operator Client and Installing on an iOS
  Device). A client built from an older commit proves the older commit.
- **The iPhone reaches the daemon,** when the contract names it. Both devices
  are on the tailnet the daemon will listen on. A VPN on the Mac can cut the
  iPhone off (#1930): turn it off, or confirm the tailnet route. Pairing comes
  after the start, against the deputy's `api_url`, so a fresh root has no
  paired endpoint to check yet.
- **Credentials need nothing from the operator** once preflight passes
  `claude_credentials` and `codex_credentials`. A Codex reviewer's first
  store comes from enrollment before the first start
  ([Enroll The Reviewer Before The First Start](#enroll-the-reviewer-before-the-first-start)),
  which leaves no hold. A Codex chain that renewal
  reports as revoked needs `codex login` and a paired client's **Resolve
  re-enrollment**
  ([Replace A Revoked Chain And Resolve Its Hold](#replace-a-revoked-chain-and-resolve-its-hold))
  before any pass can complete.
- **The liveness probe reaches the phone,** when a gate depends on it. The
  probe runs outside the daemon, so nothing in the run installs or tests it:

  ```sh
  bash scripts/daemon-liveness-probe.sh check
  bash scripts/daemon-liveness-probe.sh notify-test
  ```

  `check` must exit 0, and the operator confirms that two test notices
  arrived on the iPhone, the probe's and the observer's. On failure, run
  `bash scripts/daemon-liveness-probe.sh install` or fix the phone's
  subscription, then repeat both. Then confirm that both jobs run
  ([Watch Prod From Outside The Daemon](../daemon/README.md#watch-prod-from-outside-the-daemon)).
  Pause `prod` before the run takes the App authority, or the probe reports
  that execution is unavailable.

## Enroll The Identities And Check The Agent Tree

The daemon selects every identity through the admitted-agent tree
([Select Agents Through The Lineup](../daemon/README.md#select-agents-through-the-lineup)),
and a fresh state root holds no enrollment for the tree to name. `freesided
auth prepare` (with `-create` on a fresh deputy root whose database doesn't
exist yet) closes that gap before the first start, for both a deputy root and
a stopped `prod` (`scripts/exit-root.sh` and `scripts/prod-onboard.sh` run it
automatically):

1. **Record.** It records the two identities `agent_tree.auth_identity` and
   `agent_tree.review_auth_identity` name, once. A later settings file that
   names other ones is refused. A Codex reviewer's `review.auth_snapshot`
   must already exist; when it doesn't, `auth prepare` refuses before
   recording anything and names the path and the `enroll-codex` step
   ([Enroll The Reviewer Before The First Start](#enroll-the-reviewer-before-the-first-start)).
2. **Adopt.** It runs `freesided auth adopt` on that root, writing
   `<root>/daemon/auth-adopt.json` and `auth-adopt.log`. A root that was
   already adopted changes nothing.
3. **Check.** It compares the tree adoption emitted,
   `<root>/daemon/agent-tree.patch`, with the tree at `agent_tree.commit` in
   `agent_tree.checkout`: the mode and content of every file under
   `policy/agents` and `policy/fragments`, and of `policy/lineup` and
   `policy/agents.lock`. On a match it emits `review_configuration_digest`.
   Adoption writes nothing under `policy/agents` since #2599, so a tree
   committed before then fails the check, and the daemon refuses it too:
   migrate it first (`daemon/README.md`, Migrate a Tree That Carries
   Agents). Files under `policy/models` are not compared, so a route model
   list the operator adds survives the check.

`auth prepare` never writes to the agent-tree checkout. It applies the patch
only in a scratch repository under its root.

### The Stop On A Tree Mismatch

When the trees differ, or the checkout doesn't hold the configured commit,
`auth prepare` returns `"agent_tree_matches": false` and writes
`<root>/daemon/agent-tree.patch` (together with `auth-adopt.json` and
`auth-adopt.log`). Nothing was submitted, and the identities stay adopted on
that root. The adoption report and log name the identities, and the log can
quote a cost owner, so keep them out of shared logs. Review and commit the
patch in the agent-tree checkout, update `agent_tree.commit`, and rerun `auth
prepare` and `settings import -update`.

### Enroll The Reviewer Before The First Start

A Codex reviewer (`agent_tree.review_harness` `codex_cli`, the default)
needs its live store at `review.auth_snapshot` before the deputy's first
start. Only `freesided enroll-codex` creates it: it spends the login's
refresh token in a real rotation, verifies the result, and writes the
rotated store. Never put a raw `codex login` result at
`review.auth_snapshot`: the first refresh spends its token without
enrolling the reviewer, and enrollment then needs a new login.

With the deputy stopped, using the `freesided` the deputy will run:

```sh
install -d -m 700 <login-root> <review.input_root>
CODEX_HOME=<login-root> codex login
chmod 600 <login-root>/auth.json
freesided enroll-codex \
  -db <root>/daemon/freeside.db \
  -project <repository.project> \
  -auth-identity <agent_tree.review_auth_identity> \
  -input-root <login-root> \
  -input-file <login-root>/auth.json \
  -auth-store-root <review.input_root> \
  -auth-store <review.auth_snapshot>
rm -rf <login-root>
```

`<login-root>` is a new private directory outside `review.input_root`, never
`~/.codex`
([Enroll A Codex Subscription Identity](../daemon/README.md#enroll-a-codex-subscription-identity)
says why). The command creates the root's database when it has none yet. A
fresh database holds no recipe-gated evidence, so it needs no
`-approved-recipe`. Success prints `"attention_item_status": "resolved"`: a
first enrollment verifies its store and the daemon closes its recovery item,
so no paired client is needed. Remove the login root then; its refresh token
is spent.

`freesided auth prepare` then records the reviewer identity and adopts the
store, so stored-settings composition passes `agent_selection` and `prelaunch`'s
`codex_credentials` finds no hold. `bash scripts/exit-root.sh` stops before
`auth prepare` with these commands filled in ([Rehearse Before The Real
Run](#rehearse-before-the-real-run)).

Running `enroll-codex` again while the store is as enrollment left it
reports the same result and spends nothing. Once a refresh has rotated the
store, or after a revocation, it replaces the store and leaves a hold
([Replace A Revoked Chain And Resolve Its Hold](#replace-a-revoked-chain-and-resolve-its-hold)).

### The First Start

The first preparation always stops this way, because no commit holds the tree yet:

1. Create the agent-tree checkout (below) and set `agent_tree.checkout` to
   it and `agent_tree.commit` to its current commit.
2. Choose the cost owners and the account
   ([Name The Cost Owner And The Account](../daemon/README.md#name-the-cost-owner-and-the-account))
   and the three dated inputs, and run `freesided auth prepare -db <root>/daemon/freeside.db -create -settings <root>/daemon/settings.json -out <root>/daemon`. It reports `"agent_tree_matches": false` and writes `<root>/daemon/agent-tree.patch`.
3. Read the patch, then commit it in the checkout:

   ```sh
   git -C <agent-tree-checkout> apply --index <root>/daemon/agent-tree.patch
   git -C <agent-tree-checkout> commit -m "Adopt the baseline agent tree"
   git -C <agent-tree-checkout> rev-parse HEAD
   ```

4. Set `agent_tree.commit` to the printed commit, rerun `auth prepare`, and run `freesided settings import` (or `settings import -update`) and `settings set` for `execution` and `enabled` before starting the deputy.

Later fresh roots reuse that commit. The emitted tree depends on the identity
ids, the route names, each writer role's model and effort (`writers.<role>`;
an effort is a Freeside level: `low`, `medium`, `high`, or `max`), the
specifier's escalated model and effort when `writers.specifier_escalated` is
set, the
review model and effort (`review.model`, `review.effort`), the three prompt
packages, the three dated inputs, and, when the run has subscription
judgments on, `judgment.model`, `judgment.effort`, and
`judgment.publication_author_prompt`. It doesn't depend on the state root,
the cost owners, or the account.

Keep `agent_tree.terms_basis_date` at the value the commit was adopted
with. A changed value is a different tree and fails the check.
`agent_tree.pricing_revision` and `agent_tree.offer_not_after` are still
read but change nothing, because the tree carries no offers since #2599.

The patch creates every file, so it doesn't apply over an existing tree. To
replace a committed tree (a new writer, judgment, or review model or
effort, a changed prompt package), remove the old one in the same commit:

```sh
git -C <agent-tree-checkout> rm -r -q policy/fragments policy/lineup policy/agents.lock
git -C <agent-tree-checkout> apply --index <root>/daemon/agent-tree.patch
```

### Where The Agent Tree Lives

Keep the tree in its own local repository, separate from any Freeside working
checkout, for example:

```sh
git init <agent-tree-checkout>
git -C <agent-tree-checkout> commit --allow-empty -m "Start the agent tree"
```

- **The commit must stay.** The daemon reads the tree from an exact commit
  through git. A working branch is rebased, force-pushed, and deleted after
  merge, and a commit that only such a branch held can be pruned.
- **The tree names your identities.** A commit on a working branch travels
  with the next push. A separate repository is pushed only when you choose to.
- **A tree change is its own review.** It changes which agent each role runs,
  independent of any code change.

## Replace The Runtime

The deputy composes once per start from its stored settings, so a new build or
a stored-settings change takes effect at the next start on the same root. End
the running deputy ([Complete Deliberately](#complete-deliberately)), build
the reviewed replacement from a clean checkout, sync any changed settings with
`freesided settings import -update` (or `settings set`), and start `freesided
deputy -root <root> -listen <host:port> -prod-daemon <path>` again. The root's
tasks resume or fail on their own records. Pairing, signing material,
approvals, and attempts stay where they are. A new build opens the existing
database and never rolls it back, so keep the root's encrypted checkpoints until
the new build has served a run.

The deputy has no retained-session resume: its stored settings and the files
they name are the inputs, read at each start.

## Complete Deliberately

End the run with SIGINT (Ctrl-C in the deputy's shell) or SIGTERM. The deputy
stops its daemon cleanly and releases the App-authority writer lock. The
database and the adoption files written by `auth prepare` remain.

## Recover An Interrupted Deputy

A deputy takes no Ward rig lease, so a crash, SIGKILL, or reboot releases the
App-authority writer lock automatically when the process dies. The next
`freesided deputy -root <root> -listen <host:port> -prod-daemon <path>` on the
same root runs the same startup recovery `prod` uses (recovering daemon
reservations, scratch directories, adapter conformance, driver reconciliation,
unnamed exports, and review recovery); the root's tasks resume or fail on
their own records.

`freesided prelaunch` still takes a Ward rig lease until `#4630` prunes it. A
stale rig lease left by an interrupted `prelaunch` (or an older deputy build)
keeps `prod` from executing under the blocking `rig_lease_present` card.
Recover a stale rig lease with:

```sh
freesided rig recover -state-root <that-root>/daemon -confirm
```

After `rig recover`, and once no deputy runs, `freesided execution resume -db
<prod-db>` restarts `prod` on its settings
([Pause Execution For A Deputy Run](../daemon/README.md#pause-execution-for-a-deputy-run)).
`rig recover` rejects a live holder, a locked database, a live listener,
or resources that cannot be cleaned, and it never kills a stored PID.
Never delete a rig manifest by hand or clear the gate while the daemon
or recorded resources remain live.

Recovery first removes exactly the manifest-recorded containers. It then
deletes each recorded lineup probe network a killed model discovery or
lineup probe left: no journal owns one, so the network must show the run
and ownership labels that bind it to its recorded name, or recovery refuses
and deletes none (#3447). Last, it recovers review-owned volumes and
networks through their existing journal.
The full review namespace must belong to the stale manifest; journal
ownership, fingerprints, and lease checks still govern persistent resource
removal. A lost review receives its normal interrupted outcome, without
running a provider or advancing the workflow. Unknown persistent resources
keep the rig gate closed, and the refusal names the `container` command that
deletes each one, for a person who has checked nothing still uses it.
Recovery never creates a database, and by default it reads the review
journal only at this build's schema.

A lease left by an older build, whose database is at an older schema, makes
recovery refuse when the manifest records review volumes or networks. The
refusal names the database's schema, this build's schema, and the newest
migration file at the database's schema. It may come after the recorded
containers are removed; the gate stays closed. There are two ways out:

- Rerun with `-migrate` to migrate the database to this build's schema
  before the journal teardown, as the daemon's next start on that root
  would. Migrating is one-way: a build at the older schema can no longer
  open that database.
- Recover with a build at the database's schema, identified by that
  migration file.

```sh
freesided rig recover -state-root <that-root>/daemon -confirm -migrate
```

The deputy migrates its own root's database when it recovers its own stale
lease, because its start migrates that database anyway. A stale lease for
another root still refuses the start and names `rig recover`.

## Recover Expired Reviewer Credentials

If composition preflight fails `codex_credentials`, use the matching
remediation. Preflight still enforces its lifetime floor, identity binding,
and re-enrollment hold. Recovery creates no task and starts no agent
execution. Both procedures below need the database free, so end the deputy
first, and use the build it ran so the database stays at its schema.

### Renew An Existing Store

```sh
freesided renew-codex \
  -db <root>/daemon/freeside.db \
  -auth-identity <agent_tree.review_auth_identity> \
  -auth-store-root <review.input_root> \
  -auth-store <review.auth_snapshot> \
  -approved-recipe <approved_recipe>
```

Pass every approved recipe when the store uses more than one: repeat
`-approved-recipe` for each `retained_recipes` digest. Success reports
only readiness coordinates and creates no hold. Start the deputy again; its
composition preflight must now pass `codex_credentials`. If renewal was
interrupted, rerun it first to recover any pending rotation.

### Replace A Revoked Chain And Resolve Its Hold

When renewal reports a rejected or unavailable refresh chain, follow
[Enroll A Codex Subscription Identity](../daemon/README.md#enroll-a-codex-subscription-identity):
run `codex login`, stage its output in a separate private input root, and run
`enroll-codex` against the deputy's database and live store. Replacing a
revoked chain leaves a hold that requires a paired-device command, unlike a
first enrollment
([Enroll The Reviewer Before The First Start](#enroll-the-reviewer-before-the-first-start)):
the output's `attention_item_status` is `open`.

Serve the deputy's root with a driverless daemon:

```sh
freesided -environment ephemeral -driver disabled \
  -listen <listen> \
  -db <root>/daemon/freeside.db -state-dir <root>/daemon \
  -approved-recipe <approved_recipe>
```

`<listen>` and `<approved_recipe>` are the settings file's values. Repeat
`-approved-recipe` for each `retained_recipes` digest, and for any other
recipe the database holds evidence under, so paired-client sync can
reconstruct it. The daemon runs no agent, opens no App authority, and takes
no rig lease, so it needs none of the deputy's other settings.

Its readiness line gives the endpoint and a pairing code; a client already
paired with the deputy at the same listener reconnects, and
`freesided pairing-code -state-dir <root>/daemon` mints a fresh code. In the
paired client, inspect the hold's exact digest, fence, and expiry, then choose
**Resolve re-enrollment**. The daemon cannot accept the hold on your behalf.
Stop it with Ctrl-C when done, then start the deputy again.

Recovery leaves the task count unchanged; for an exercise requiring its first
task from the client composer, keep the database at zero tasks and use the
client-submission path below.

## Reseed A Pinned Image That Stopped Resolving

A pinned image reference (`images.exporter`, `images.agent`, or
`images.review`) can stop resolving between runs: the local container store
loses its entry under the digest. The cause is not known (#2309). The digest
is unchanged, so a reseed from a registry that still holds it restores the
entry without a rebuild.

**The symptom.** `freesided prelaunch` fails an `images` check, `freesided auth
prepare` fails `exporter_image`, or `prelaunch`'s composition group reports that
an image is not in the local container store; each names the reference. A
container create that fails on it names the image too, in `auth-adopt.log`
or the deputy log. To confirm, `container image inspect <ref>` reports
`image not found`.

**When the port's registry is running.** Pull the digest reference from it
over HTTP:

```sh
container image pull --scheme http <ref>
```

A plain `container image pull <ref>` tries HTTPS and fails with
`bad protocol version` against a local registry.

**When it is a project image and its registry is stopped.** `freesided
onboard -local-registry-port <port>` keeps its registry container but no
local tag. Find the container by its label, start it, and pull as above:

```sh
container list --all --format json   # the entry labelled ai.freeside.project-image.registry-port=<port>
container start <id>
container image pull --scheme http <ref>
```

**When it is a script-built image and no registry runs on that port.** The
`scripts/build-*-image.sh` scripts remove their temporary registry but keep
the image's tag, which `container image list` still shows under
`127.0.0.1:<port>/<name>`. Start the same pinned registry helper on the
reference's port, push that tag to it, pull the digest reference, and remove
the registry. `<port>`, `<name>`, and `<tag>` are the reference's port, image
name, and that tag:

```sh
container run --detach --name freeside-reseed-registry \
  --publish 127.0.0.1:<port>:5000 \
  docker.io/library/registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373
until curl --silent --fail http://127.0.0.1:<port>/v2/ >/dev/null; do sleep 1; done
container image push --scheme http 127.0.0.1:<port>/<name>:<tag>
container image pull --scheme http <ref>
container delete --force freeside-reseed-registry
```

The push sends the cached image, so the pull by digest gets the same bytes
and the pinned reference does not change. Settings stay as they are.

**When neither works.** If no registry holds the digest and no cached tag
does either, so the pull by digest fails, rebuild the image and re-pin its
new digest in the settings.

**To confirm.** `container image inspect <ref>` now succeeds, and
`freesided prelaunch` passes its `images` checks.

## Submit A New Task From A Client

This is the live creation exercise for #1360 and the Mac/physical-iPhone
acceptance retained by #1211. It needs current installed clients and the
normal authenticated App, policy, admission, and specification-approval
gates. Hermetic HTTP tests do not replace this evidence.

`manual_submission_config` in the settings names the operator-owned JSON
described in the
[daemon guide](../daemon/README.md#configure-client-task-submission); an
empty value disables client tasks. The daemon reads and validates it once at
start, so an edit takes effect at the next start, and a file with an empty
`projects` array disables new submissions. A paired client's submission binds
this launch implicitly: the deputy creates the task only for a configured
project whose policy and commit author the launch admits, and answers any
other project as unconfigured.

### The Publication File And Work-Unit Declaration

A CLI submission whose task file is exactly one GitHub issue URL names the
issue in its publication file, with the record a client-composed task saves:

```json
{"recipe": "freeside.client-publication/v3",
 "source_issue": "https://github.com/<owner>/<repo>/issues/<number>",
 "commit_author": {"app_slug": "canonical-app-slug", "bot_user_id": 123}}
```

Composition preflight refuses a publication file that omits `source_issue` for
such a task or names anything but the task's issue. What the pull request then
carries depends on where the issue lives:

- **An issue in the managed repository:** `Closes #<number>`, or
  `Refs #<number>` when the closure is declined. Under the human closure
  gate (`gates.source_issue_closure` set to `true` in the app's Workflow
  settings pane), the
  publisher opens the pull request as a draft carrying `Refs #<number>` and
  holds it there until the closure card is decided. An approval that keeps
  the resolves flag marks it ready with `Closes #<number>`; a decline, or an
  approval that turns the flag off, marks it ready with `Refs #<number>`.
  The card is an effect-proposal card in a paired client's inbox. Its
  subject is the proposal batch, not the task, so `freesided inspect task`
  lists it under the run's `closure_cards` and never in `items`, and
  `freesided inspect proposals` lists it while it is open. Only the approval
  path has run live.
- **An issue in another repository:** `Source issue: <url>`, which closes
  nothing.

A publication file with a literal `title` and `body` is still accepted for any
other task file. Its text is published as written, with no publisher-written
issue reference. `freesided submit -h` describes both forms.

Under either form, the pull request ends with the publisher's Verification
section: the recipe commands Freeside ran at the head, the independent
review's outcome with any declined or deferred finding and its recorded
reason, and a closing line saying the rest of the description is its author's
account. The section holds no digest: the store keeps the full review record,
and the clients show its dispositions.

The work-unit declaration is required for every new submission. It says when
the task is finished, and the smallest one finishes the task when its pull
request merges:

```json
{"completion_criterion": "bound_pr_merged"}
```

Composition preflight and `freesided submit` each refuse a new submission
without it, because the daemon records completion against the declaration: a
task accepted without one never finishes when its pull request merges, and it
keeps its work-in-progress slot. A task the daemon accepted before this rule
is left as it is and stays "Ready" after its merge. Release it with
`freesided abandon -db <database> -task <task-id>`. The command releases the
slot, closes that exact workflow episode, and expires its open decisions and
notices. These steps commit separately. If one fails, inspect `episode`,
`workflow_closed`, and `cleanup_complete`, then repair the reported episode
with `freesided abandon -db <database> -task <task-id> -episode <episode>`.
A delayed repair cannot release newer work. Closure refuses new engine dispatch
claims and publication. A winning claim may finish downstream preparation and
launch; closure neither revokes it nor undoes a dispatched effect.
Their late results remain history and consume capacity until the
normal release evidence exists. An explicit reasoned reattempt still needs
an approved specification, valid lineage, no cancellation fence, and cap-checked
admission. Upgrading does not infer closure from historical abandonment.

### The Visibility Seed

The client composer now reads configured projects from `/sync/bootstrap` and
offers a configured project even before it holds a task (#1332), so a seed
task is no longer required to make a project visible in the composer. #1405
tracks removing the visibility seed from the exit-run procedure and skill.
Until #1405 lands, for a fresh root, submit a seed task for the project from
the CLI, as in [Start And Verify](#start-and-verify), before the client
exercise. The seed spends one real specification execution and produces a
spec-approval attention item; leave it unapproved, since approving it would
run the throwaway seed to implementation. The writer identity has a single
execution slot, so the client task's specification run queues behind the
seed's until the seed reaches that gate, a few minutes. This is an accepted
trade-off while the procedure keeps the step (#1405).

### The Exercise

1. Confirm the chosen project has no existing task for your source. For the
   requested gh-imgup exercise, use
   `https://github.com/freeasinbird/gh-imgup/issues/82` as one line. When the
   exit condition requires source-issue closure, the agent must give the
   operator the exact bare canonical URL before submission, with no prose or
   trailing punctuation. Prose-wrapped URLs remain valid task input but do not
   save a publication source reference. Never pre-create this exercise's
   target through the CLI: the target must be the task the client composer
   creates.
2. Enter that source in the client composer and submit. Record the command
   result, the new task ID, its specification-run ID, and the returned sync
   state. Verify the task name and run timeline on each client the exit
   contract names, or in the task record when it names none.
3. Read the task's record with `freesided inspect task` and confirm it is the
   client's task, not the seed's, in the configured project.
4. Follow the normal clarification or specification flow for that task. The
   exit contract decides whether a person approves the specification (the
   exit-run skill, Run the Deputy, step 4); the manual-submission file's
   `gates.spec_approval` carries the setting. Each deliberate client
   submission of the same project and source creates a distinct task, so a
   second submission is a second task, not proof of reuse; record exactly one
   as the target.

The deputy runs the client's task like any other: after the specification is
accepted, it runs implementation, review, and publication, and the task record
shows each step. A ready publication continues to the walkthrough on the
clients the exit contract names. Under the human closure gate, the operator
decides the closure card in a client inbox before the merge, and the pull
request stays a draft until then. `gh pr view <number> --repo <owner/repo>
--json isDraft,body` confirms it left draft with the final reference; the
merge waits for that. Record the target task's evidence separately from the
seed's, and leave live acceptance outstanding if the approved inputs or a
physical client the exit contract names is unavailable.

### Next Exit-Run Commands

For the #1211 exit run against `freeasinbird/gh-imgup#82`, after a fixture
pass on the same build or one `runtime-diff` carries ([Rehearse Before The Real Run](#rehearse-before-the-real-run)),
with the settings file naming the manual-submission file and `prod` left
running:

```sh
freesided prelaunch -root <root> -task /absolute/seed-spec.md -policy /absolute/policy.json \
  -publication /absolute/publication.json -work-unit /absolute/work-unit.json
freesided deputy -root <root> -listen <host:port> -prod-daemon <installed-prod-freesided>
# in a second terminal, the visibility seed for a fresh root (it waits while
# the deputy is still starting):
freesided submit -db <root>/daemon/freeside.db \
  -project <project> -task /absolute/seed-spec.md -policy /absolute/policy.json \
  -publication /absolute/publication.json -work-unit /absolute/work-unit.json
# once the client composer has created the target task, with the task id from
# the composer's result (submit's task_id names the seed's task):
freesided inspect task -db <root>/daemon/freeside.db -task <task-id>
```

Verify the published head on both paired clients, then end the deputy
deliberately with Ctrl-C. These are the commands only; every step between
them is in [An Exit Run In Order](#an-exit-run-in-order).
