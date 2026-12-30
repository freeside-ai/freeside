# api

The OpenAPI spec: the single source of truth for the daemon/client boundary (`docs/plan.md` §5.14).

Task lifecycle has its own display vocabulary: `active`, `finished`, `stopped`,
and `abandoned`, plus null for unaffected work without a run. Confirmed queued
work can be stopped without a run or current position. Cancellation remains a
separate record; neither its acceptance nor a finished run proves quiescence.
The task's `wip` field supplies admission membership independently of display.

- **Toolchain:** OpenAPI (spec only).
- **Scope boundary:** the spec and nothing else. Generated code lives with its consumers (`daemon/`, `app/`), never here. Any spec change is treated as a migration.
- **Status:** `openapi.yaml` holds the **provisional** schema for the §5.14 sync surface (bootstrap snapshot, attention/runs/conversations read surfaces, ClientCommand submission, digest-addressed attachment upload), provisional until exercised by real clients (plan §11 Wave 0; decision record in `docs/history/decisions.md`). The daemon serves this surface (`daemon/internal/signet/http.go`) and the Swift client consumes the generated client under `app/Sources/FreesideAPI`. Schemas mirror `daemon/internal/domain` field-for-field; entity examples are lifted from that package's golden files so the linter proves they validate.
- **Contract digest:** the contract identity is `sha256:` plus the lowercase hex SHA-256 of `openapi.yaml`'s exact bytes. Neither side commits the digest value as a constant; each computes it at runtime from a byte-exact copy of `openapi.yaml` compiled into its binary (`daemon/internal/signet/openapi.yaml` via `//go:embed` in `contract_spec.go`, and `app/Sources/FreesideAPI/openapi.yaml` bundled in `FreesideAPI` and hashed in `APIContractDigest.swift`). `scripts/api-contract-digest.sh` prints the digest, and `--write` writes the daemon's spec copy alongside the two generated compatibility-constant files (`daemon/internal/signet/contract_digest.go`, `app/Sources/FreesideAPI/ContractDigest.swift`), which hold only the spec's compatibility level and floor (Compatibility Level below). The daemon reports the digest on `GET /health` (`contract_digest`) to name its contract; no client treats a digest difference alone as a skew. `scripts/check.sh api digest` (which runs `--check`), the daemon's `TestContractDigestMatchesSpec`, the app's `APIContractDigestTests`, and the app's `generate` drift check all fail when the spec changes without refreshing the copies or constants; `app/scripts/generate-api-client.sh` copies the app mirror and runs `--write` so a client regeneration refreshes them together.
- **Validate:** from the repo root:

  ```sh
  bash scripts/check.sh api lint
  ```

  `api/vacuum.ruleset.yaml` documents the two deliberately disabled rules and the custom rules that `-f api/functions` loads (Response Tolerance below). `scripts/check.sh api policy` lints each fixture under `api/testdata/policy/` and fails unless the fixture fails the rule its first line names, so a custom rule that stops matching fails CI. `mise.toml` pins the vacuum version, and `scripts/check.sh` runs that version from `PATH` or through mise. CI runs the same step with its own checksum-verified copy of the binary (`.github/workflows/api-ci.yml`). To change the version, follow Pinned Check Tools in `daemon/README.md`.

## Response Tolerance

An app built from an older contract keeps decoding responses from a newer
daemon wherever the change only added fields; the daemon stays strict on
the way in.

- **Responses tolerate added fields.** An object schema a response can
  reach, through any chain of `$ref`s, leaves `additionalProperties` open,
  so the generated client ignores a field it doesn't know. Leave the
  keyword out rather than writing `true`, which makes the Swift generator
  add an `additionalProperties` property to the type.
- **Requests reject them.** An object schema only requests use sets
  `additionalProperties: false`. A schema both directions use
  (`AlternateAgentChoice`, `AlternativeChoice`, `TaskLineSelection`,
  `TaskProposalScope`) stays open in the spec, and the daemon's strict
  decoder still rejects an unknown field in it on the way in.
- **Responses tolerate added enum members.** Every string enum of two or
  more values that a response reaches lists `unknown`, and the app decodes
  a member it doesn't know as `unknown`. Unless the enum's description
  says otherwise, the daemon never sends `unknown` and rejects it in a
  request. A constant, a null marker, and a property a `oneOf`
  discriminates on are exempt: a new union arm is a breaking change.
- **Order matters in a union with no discriminator.** A client tries
  `CommandRejection`'s arms in order and takes the first that decodes, so
  an arm goes before any arm whose required fields are a subset of its own.
- **Enforced by the lint.** `api/functions/responseTolerance.js` backs the
  rules `response-schemas-tolerate-added-fields`,
  `request-schemas-reject-unknown-fields`, and
  `response-enums-list-unknown`. They read the unresolved
  document (`resolved: false`), because vacuum's resolved document inlines
  every `$ref` and so hides which schema a response reaches.

## Compatibility Level

An app keeps working against any daemon that still serves it, and refuses
plainly when it can't (#3109). Two integers under `info` in `openapi.yaml`
carry the rule; `scripts/api-contract-digest.sh` compiles both into the
daemon and the app beside the digest, and `GET /health` reports them as
`compatibility_level` and `compatibility_floor`.

- **The level counts breaking changes.** `x-compatibility-level` rises by
  one with a change that breaks an app built before it: a response field
  removed or retyped, a response enum member removed, a one-value response
  enum widened, a new arm in a response union, a request field made
  required or removed, a route or response status removed. An additive
  change, the kind Response Tolerance above makes safe, leaves it alone.
  It never goes down.
- **The floor is the oldest app a daemon serves.** `x-compatibility-floor`
  is the lowest app level a daemon built from the spec still serves. A
  breaking change raises it to the new level, unless the daemon
  deliberately keeps serving the old shape. It never goes down and never
  exceeds the level.
- **Level 10 keeps the floor at 8.** Only `control_automation` can receive
  the new receipt or conflict. Older commands keep their response shapes.
  The `automations` feature advertises the operator-only partial read.
  Refetch on reconnect, after controls, and periodically while viewing
  even at equal revision. Internal writes can leave the heartbeat unchanged.
  Only bootstrap makes the full cache current. Recorded grants and accepted
  guidance never prove live authority. Enable requires its own revision-bound
  admission and is unavailable here.
- **Level 9 keeps the floor at 8.** Run holds omit image upkeep details,
  and effect proposals omit image-policy adoption facts. The generated
  level 8 client decoded both responses without those keys. The daemon
  never sends the retired adoption kind and returns 404 for its facts.
- **Level 8 requires both peers to upgrade.** Launch limits now accept
  `-1` for Unlimited or a positive integer. The daemon rejects zero. Omitting
  a request field preserves it. Judgment call limits remain positive.
  Older apps assume positive launch counts, so the floor also rises to 8.
  Upgrade the daemon first, then both apps. Until both peers are current,
  health remains readable and the app prompts for the missing upgrade.
- **The app decides; the daemon never refuses on version.** An app whose
  level is below the daemon's floor stops syncing, sends no command, and
  asks the operator to update the app. An app whose level is above the
  daemon's level asks for a daemon update the same way. Every other pair
  syncs, with the feature list turning off what an older daemon lacks. A
  daemon that omits both fields reads as level 0, floor 0. The two fields
  and the rest of `HealthStatus` an app reads never change shape: an app
  that can't decode `/health` can't learn it was refused, and keeps
  syncing as if no verdict had come.
- **`scripts/check.sh api compat` keeps the level honest.** It runs
  `scripts/api-compatibility-check.sh`, which diffs `openapi.yaml` against
  its merge base with `origin/main` using `oasdiff` v1.35.0 and fails a
  breaking change that leaves the level unchanged, a level or floor that
  goes down, or a floor above the level. Locally the step needs `jq` and a
  fetched `origin/main`, and runs `go run github.com/oasdiff/oasdiff@v1.35.0`
  unless `OASDIFF` names another command; CI installs a checksum-verified
  binary of the same version (`.github/workflows/api-ci.yml`). Keep the
  version in step across the script, the workflow, and this line.
  Freeside's verification recipe doesn't run it: the recipe names the
  other api steps, because the offline project image has no `oasdiff`
  and no merge base (#3262).
- **`oasdiff-severity.txt` sets the project's breaking set.** oasdiff
  reads it with `--severity-levels`; the file allows only `<check-id>
  <level>` lines, so its reasons live here. A new `oneOf` arm in a
  response (`response-body-one-of-added`, `response-property-one-of-added`)
  is pinned to `err`, which also stops oasdiff lowering it inside an
  `allOf`. A request property removed (`request-property-removed`, `warn`
  by default) is pinned to `err` too, because the daemon rejects a request
  body field it doesn't know, so an older app that still sends it fails. An enum member added to a response
  (`response-property-enum-value-added`,
  `response-mediatype-enum-value-added`) drops to `info`, because every
  response enum of two or more values lists `unknown`. That drop hides one
  real break oasdiff can't tell apart: a one-value response enum widened.
  The check doesn't catch it, so the author and reviewer raise the level
  by hand for one.
- **Level 4 kept the floor at 0.** It widened `DeviceScope` from the
  one value `operator` to `operator`, `submit_only`, and `unknown`. A
  level 3 app reads `DeviceScope` only in a pairing preview's
  `granted_scope`, so a `submit_only` code's preview fails to decode there
  and the app can't pair with it. That is the refusal it should give. With
  an `operator` code it pairs as before, never meets the `403` a
  `submit_only` device gets, and ignores the added `scope` and `repo`
  fields, so the daemon still serves it.
- **The transcript's `omit_prompt` parameter left the level at 4 and the
  floor at 0.** Only a request that sets `omit_prompt=true` gets a null
  prompt in place of the loaded one, so an older app that never sends it
  gets the same answers as before, and an older daemon ignores the
  parameter from a newer app.
- **The transcript's required `format` field left the level and floor
  unchanged.** It is an added response field, so an older app ignores it.
  A newer app reading an older daemon's answer, which has no `format`,
  decodes it as `unknown`, the same as a value it doesn't know, and shows
  the transcript as inert raw lines rather than guessing a protocol. Only
  the transcript response takes that fallback; every other required field
  still fails to decode when it is missing.
- **Level 5 kept the floor at 0.** It added the `CompleteTaskRecord`
  arm to `CommandResult.record`, a new `oneOf` arm in a response. Only an
  app that sends `complete_task` can get that record, so a level 4 app
  never meets it, and it reads the added `completing`, `operator_completed`,
  and `task_operator_completed` values as `unknown`. The daemon still
  serves it. A daemon that doesn't serve `complete_task` yet answers 400
  with reason `unknown_command_kind`.
- **Level 6 kept the floor at 0.** It added the `DeleteTaskRecord` arm
  to `CommandResult.record`. Only an app that sends `delete_task` can get
  that arm, and a level 5 app never sends it. The `deleting` task
  lifecycle and the `task_delete` feature are response enum members that
  an older app reads as `unknown`, and a daemon serves neither until
  `GET /health` lists `task_delete`.

## Task Submission Duplicate Refusal

`submit_task` creates a new task for every new `command_id` unless it sets
`refuse_unfinished_duplicate`. With the flag, the daemon answers 409
`UnfinishedDuplicateRejection` (`reason: unfinished_duplicate` and the
existing `task_id`) and writes nothing when an unfinished task in the same
project already holds byte-identical source text. An exact replay of an
accepted `command_id` still returns its original result first, and the flag
is part of the replay fingerprint. The new arm raised the level to 3 and
left the floor at 0, because only a command that sets the flag can get it.

## Task Cancellation Contract

`stop_task` on `/commands` accepts a paired device's task ID, project ID,
expected sync epoch, and observed task snapshot version. It persists an
immutable receipt and task fence. The task's `cancellation` field is null or
carries `requested`, `failed_to_stop`, or `confirmed` independently of lifecycle
and WIP. Exact command replay returns the original receipt and revision.
A new command is accepted when its version is between 1 and the current
revision, so unrelated revision movement no longer rejects it; a stale epoch
or a greater version returns the current task snapshot and epoch.

This contract has no runtime acknowledgement producer or task Stop control.
Acceptance stays pending until #1368 supplies bound quiescence evidence;
#1344 owns stopped lifecycle/WIP and #1369 owns controls. No client may set
cancellation state. The mock also stays pending unless a test explicitly seeds
acknowledgement evidence. See [the plan](../docs/plan.md#59-durability-effectively-once)
for admission/publication ordering, late results, and restart reconciliation.

## Task Deletion Contract

`delete_task` on `/commands` soft-deletes a task. It carries the same
bindings as `stop_task` (task ID, project ID, expected sync epoch, and
observed task snapshot version) and follows the same epoch, version,
revocation, and replay rules. A `submit_only` device gets 403. The receipt,
`DeleteTaskRecord`, holds the request and a nullable
`cancellation_request_id`: null when the task held no WIP and the delete
committed in the accepting transaction, otherwise the cancellation the
delete requested or joined. A pending delete shows lifecycle `deleting`
and commits in the transaction that records that cancellation
`confirmed`. A delete while an operator completion is pending, or the
reverse, answers 409 `StaleTaskRejection`.

A deleted task and the runs, attention items, deliveries, conversations,
and schedules it owns leave bootstrap and every list read; a direct read of
any of them, and any command that names the task, answers 404. Deletion
removes no record, so a later restore stays possible.

The daemon serves `delete_task` only once `GET /health` lists `task_delete`
(#4604). Until then it answers the command 400 `unknown_command_kind`. The
mock server serves it both ways: at once for a task with no WIP, and
pending, with a test hook that confirms it, for one that holds WIP. See
[the plan](../docs/plan.md#4-the-attention-model) (Core Records) for the
teardown order.

## Usage and Routing Command Contract

Each recorded pool includes both concurrency limits and sorted, unique
`auth_identity_ids`. Membership includes identities without enrollments.
An empty pool has an empty list. Collector candidates remain in `enrollments`.

The bootstrap carries `usage_pools`, each pool's usage record, and
`routing_policy`, the current routing policy or null. Each record is written
at a new revision, so the heartbeat sees it change. A pool with no record yet
projects version 0 at the serving revision. Each window reading carries
`stale_at`, the earlier of its reset and `observed_at` plus the daemon's
refresh age, the same age collection uses: twice the doctor interval. Each
pool carries `recorded_exhausted_marks`, every exhausted mark its record
holds; a client lapses each by its `resets_at`, as it does `stale_at`, so the
list changes only with a write.

The bootstrap also carries `agent_catalog`, never null. Its `enrollments`
list every client enrollment the daemon holds, each with the models its
harness last reported (`discovery`), or null when discovery recorded none; a
new record moves the revision. Its tree part is the committed agent tree's
lineup, the selection per bound role; without a committed tree, `lineup` is
empty and `lineup_revision` is null. A client offers selections on a listed
enrollment that its discovery serves. The heartbeat carries the tree's
`lineup_revision`.
It changes only when the daemon restarts on a changed tree, which moves no
revision, so a client bootstraps when it differs from the adopted catalog's.

A task line on the wire is in one of two encodings, exactly one non-null: a
line recorded before selections existed carries its `agent` name with a null
`selection`, and every later line its `selection` (enrollment, model,
effort) with a null `agent`. A client writes selections only, in
`submit_task`, `change_task_line`, and a proposal start's `task_lines`. A
selection whose enrollment the daemon lacks, or whose recorded discovery
lists no such model, or no such effort for it, is 400 naming the field, such
as `task_lines[0].selection.effort`, never the text. An enrollment with no
recorded discovery passes on shape, and admission decides when the role
runs.

Five `/commands` kinds act on them. None carries `expected_entity_version` or
`expected_bindings`. Each records an immutable receipt in the transaction that
applies it, and an exact replay of its `command_id` returns that receipt and
revision. A `command_id` names one command of any kind.

- **`refresh_usage`** asks for a pool's usage to be read now. Once it accepts
  the command, the daemon starts a collection that begins after it, as
  `freesided auth refresh-usage` does, and never waits for it: the receipt
  comes first, and new readings arrive in the pool's usage record at a later
  revision, never in the receipt. During a failure backoff it starts none. An
  unknown pool is 404.
- **`set_pool_limit`** sets one or both positive integer limits on an existing
  pool. Omit a field to keep its transaction-time value. Null is malformed.
  The receipt echoes only requested fields with a `requested_` prefix, gives
  both previous and resulting limits, and sets `recorded` when the pool
  changed. A no-op still receives a replayable receipt.
- **`reassign_collector`** names the enrollment that reads a pool's usage, as
  `freesided auth set-collector` does. The new collector commits with the
  receipt, at one revision, and a collection under it starts after.
  Naming the current collector records the receipt and nothing else. An
  enrollment not on that pool is 400.
- **`change_task_line`** sets one role's line on a task, as `freesided
  task-line` does, or clears it when `selection` is null. The record
  carries `recorded: false` when the role already had that line, and `line`,
  the role's line afterwards or null when it has none. A role whose attempt
  runs is 409 with the current task snapshot and sync epoch.
- **`set_routing_policy`** replaces the whole policy, as `freesided routing
  set` does. `expected_revision` is the revision the client saw, null or
  omitted when it saw none. Any other current revision is 409 with the
  current policy, so two operators can't overwrite each other. Each role
  orders enrollment ids in `enrollments`; an `agents` key is 400. An
  enrollment the daemon doesn't hold, one whose identity is disabled, one
  whose discovered models lack the role's lineup model and effort, and one
  repeated in a role are 400, by the role and the entry's position, never
  the id. `drain_first_account` names the usage pool that takes every new
  task ahead of reset order; null or omitted clears it, as a set without
  `-drain-first` does. A pool no ordered enrollment is on is 400. The same
  orders and account record nothing. A policy comes back with each role's
  `enrollments`, or the `agents` a revision set before policies ordered
  enrollments recorded, the other null.
- **`move_parked_task`** moves a task parked on its implementer's exhausted
  quota window to `choice`: an enrollment the park's hold offers in
  `alternate_agents`, with a model and effort its catalog serves, null for
  the lineup's. The daemon re-derives the offer against current state and
  refuses with 400 when the task is no longer parked, the enrollment no
  longer qualifies, or its catalog doesn't serve the model or effort,
  recording nothing. The record carries the choice, the alternate-agent
  retry record with the selection the choice resolved to, and the task lines
  the move set: the implementer on that selection, and each other role the
  routing policy orders an agent on that pool for, unless an operator set
  its line (`daemon/README.md`, Retry Or Move A Task To Another Agent).

## Automation Control Contract

Use `GET /automations` to choose one served project and role. The holder
digest and grants describe recorded configuration. Superseded holders,
missing proof, and unsupported controls offer no action. A partial result
can include a confirmed tracker edit, an uncertain call, and a pending host.
Only the individual confirmed effect has succeeded.

A `retarget_pr` effect moves an open child pull request off a merged branch.
`child_pr` names that child. The member and the field are additive: an app
that predates them shows the action as `unknown`, so the compatibility level
and floor stay as they are.

Send `control_automation` with the displayed epoch, project ID, numeric
repository ID, role, generation, and control revision. Signet rechecks the
operator and the selected control in the receipt transaction. A stale
binding returns 409 with `current_automations`. Inspect the replacement
before issuing a new command. Retry a lost response with the same device,
command ID, and payload to recover the original receipt and revision.

- **Pause** prevents new dispatch and keeps in-flight attempts visible.
- **Resume** requires a paused, enabled role and revalidated grants.
- **Revoke** disables the role and revokes the holder generation.
- **Reconcile** requests another look at uncertain attempts under the
  current snapshot and grants. Acceptance leaves their outcomes unknown.

Production has no control adapter. None of these requests can enable a
role, change a designation, enroll a source, or expand a grant.

## Workflow Policy Command Contract

The bootstrap carries `workflow_policy`, never null: the six keys the app's
Workflow settings pane exposes (the three `gates.*` keys and the three
`follow_up_filing.*` caps), each with its effective value and `origin`, the
layer it came from. `general` lists every key at the general value or the
default, and `projects` lists the same keys for each project the daemon
serves, at the project's value, else the general value, else the default.
`set_by` and `set_at` name the revision that set the winning layer, null for
the default. `revision` is the newest workflow policy revision, 0 before any
change. A task resolves these keys when it is created, and its run keeps
them; the daemon never reads them from the manual submission config file
(`daemon/README.md`, Configure Client Task Submission).

**`set_workflow_policy`** sets or clears one layer of one key. It carries
no `expected_entity_version` or `expected_bindings`, and records an
immutable receipt like the commands above. `scope` is `general` or
`project`; `project_id` names a served project exactly for `project` and is
null for `general`. `value` is `"true"` or `"false"` for a gate and a
positive decimal integer with no sign or leading zero for a cap; null clears
the layer. An unknown key or scope, a value the key does not take, a scope
and `project_id` that disagree, and a project the daemon does not serve are
400, never repeating the value or project. `expected_revision` is the
revision the client saw, null when it saw none; any other current revision
is 409 with `current_workflow_policy`, the projection as of the last
committed revision. The record echoes the request and carries `recorded`,
false when the layer already held the value, and `revision`, the workflow
policy revision after the request. The new revision's `set_by` is
`device:<device_id>`.

## Restart Readiness Contract

`GET /restart-readiness` tells an update whether it can restart the daemon
now without cutting short running work. It returns the update drain in force
(or null), each kind of running work as a kind and a count, and `ready`.
`ready` needs a drain: without one, a launch can start the moment after the
read, so an empty blocker list alone proves nothing. The read changes no
state.

The daemon reports `execution_launch`, `review_launch`, and
`credential_lease` today, the kinds its store records. The other five kinds
(`verification_job`, `image_build`, `probe`, `proof_pass`, `publication`)
exist only in the running daemon, and #3104 adds them when it lets an update
request a drain.
Until then no drain can be in force, so `ready` is never true.

A drain in force also shows on the sync surface as an `update_drain` entry in
`unattended_operation.stops`, with null `item_id` and `command_id` and `since`
set to when the drain began. The daemon starts sending it in #3104, in the
same change that makes it hold launches.

## Host Loss Declaration Contract

`declare_host_lost` is offered only on a `system_health` item that carries
`host_loss_binding`, and the two always come together. The binding names the
host, each launch it held when the item was last written, and the enrollment
each launch runs under (`auth_identity_id`, null for none). A client shows
what the declaration ends before it sends the command: every launch the
binding names ends, whether or not it still runs on the machine.

The command carries no payload of its own. The daemon compares the stored
binding with the host when it accepts the command. A binding that no longer
matches is refused with 400 and changes nothing; the item is rewritten or
resolved on the daemon's next pass over its hosts. The concluded item keeps
its binding.

## Settings Read Contract

`GET /settings` returns the stored instance settings record and one record for
each project that holds at least one settings revision, in project id order, at
one `as_of_revision`. Like `GET /execution-hosts`, it is a partial fetch
outside the bootstrap snapshot, and every settings write (`settings set`,
`settings import`, no-image onboarding's recipe binding, or an execution pause
or resume) advances the server revision so a client knows when to read again.

Each record carries its head `revision` (0 when the instance has no revision)
and every section of its scope in declaration order
(`AllInstanceSettingsSections` and `AllProjectSettingsSections`). A set section
carries its stored JSON `value` (free-form JSON: object, array, or string),
`set_by`, `set_at`, and `set_revision`; an unset section carries nulls for all
four. `section` is a plain string so adding a section needs no schema change.
`projects` is an empty array when no project holds a revision.

The read writes nothing and runs no settings gate: it serves what is stored,
which is not a grant because the gates re-check a record when they use it, so
a record the gate would refuse still reads. Clients cannot edit run settings
over this surface. `GET /health` advertises the `settings` feature when a
daemon serves this route.
