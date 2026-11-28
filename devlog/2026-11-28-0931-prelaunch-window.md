# Check An Unattended Window Before Leaving (#3407)

Work unit: #3407. Scope: `daemon/cmd/freesided`, `daemon/README.md`, and
`devlog/`. The change sits in `cmd/freesided/prelaunch.go`, a Tier A path
because prelaunch builds an issue-inspection token source, so the note is
mandatory. The window checks themselves mint nothing and read no
credential. Builds on `devlog/2026-10-24-1017-prelaunch-command.md`.

## Decisions

**Read recorded state only, over the live tip, a rebuild, or the secret.**
Each window check reads the settings and the database prelaunch already
opens read-only, so the checks run under `-no-live` and spend nothing.
Credential expiry comes from the generation's recorded `token_expiry`,
never from the credential file. The image check reads the tip and
refusals image upkeep recorded and names when the tip was observed,
since fetching the live tip needs a GitHub token and trying a rebuild
spends a build. The cost: a tip
that moved after the deputy last ran is not seen. The owner settled this
at planning (issue body, 2026-11-28).

**Judge expiry by each role's admission for a run admitted as the window
ends, over the issue's one "later than the window's end".** The contract
called that admission's rule, but each role's admission has its own. A
writer's requires `admittedAt + attempt budget + 5m`, the budget being the
ward handoff timeout (about an hour), so a writer credential that expires
within that of the window's end stops being admitted inside the window
and the single rule passed it. Review admission checks `now` with no
margin, and nothing on a `refresh_on_demand` store its source refreshes
under its lease; a Codex generation's recorded expiry is its first access
token's, so judging the reviewer as a writer failed every run with a fix
that could not clear it. A wardless role takes the margin over its call
site's timeout, which is not modelled. The check now calls
`ValidateGenerationExpiryMargin` per role and names the last admission
time. The
budget is unexported ward state (`Config.withDefaults`), so
`prelaunchAttemptBudget` copies its default over the settings' writer
stop timeout, the one field the deputy sets. A drift between the copies
misjudges only a credential that expires within the difference. Review
asked for a test that pins the copy to ward; declined, since building a
ward backend needs a full container runtime fake, and the fix is ward
exporting the resolved budget.

**Read the run's roles through the routing policy.** The contract named
the lineup and task lines, but the router replaces a policy-ordered
role's lineup enrollment with its order's (`engine.routeCandidates`), so
the lineup alone failed a pool the policy routes away from and passed
one it routes to. Each role now carries the selections it can run on: a
task line alone, else the order's enrollments at the lineup's model, else
the lineup line. A routed role drops the enrollments the router can't
resolve (absent, or on a disabled or unbound identity) and runs its
lineup line when none resolves; whether the catalog serves the model is
not checked. Every candidate's credential is checked, since the router
does not skip an expiring one; a role is held by usage only when every
candidate is, since the router takes the first open pool. Shadow lines
are left out, since a shadow call stops no work. The router's other rules
(an escalated specifier's order, one pool per task) are not modelled.

**Pass a usage window that resets inside the window, naming the reset,
over failing every exhausted window.** The quota park resumes parked work
at the reset, so such a window delays work but does not stop it until
morning. A refusal mark with no reset takes the reading's, as the quota
park does (`engine.quotaParkHold`); with neither, or a reset at or after
the window's end, the check fails. A candidate with several exhausted
windows frees at the latest of their resets. Marks are scoped to the
run's models with `ExhaustedMarksForModel`, as the router reads them, so
a window that limits only a model the run never launches does not fail
it.

**Fail the image check only on an unanswered refusal at the tip from the
pointed image.** A refusal an adoption answered is not settled: upkeep
measures the tip again (`engine.ImageUpkeep.settledRefusal`). A host
fault still fails, since attempts at the tip hold until upkeep succeeds,
even though upkeep retries it. A recorded tip counts only for the
settings' repository and base, as project readiness reads it.

**Fail the macOS executor only on a broken install piece or a failed pass
for this exact configuration.** The deputy's start runs the full
conformance pass and fails at start on a broken slot, so a missing record,
one for another configuration, or an unfinished (`superseded`) pass is
noted, not failed. The configuration digest is built as
`daemoncompose.ComposeHostVerificationExecutor` builds it, from the same
settings; a drift between the two copies would only make a record read as
another configuration's, which passes with a note. The install check
reuses `freesided macverify check`'s defaults for the group, ids, anchor,
label, and sudoers name, which the settings do not carry, so an install
made with other flags may read as broken; the fix says to run the check
with them. Review asked to note rather than fail that case; declined,
because the contract's main signal is an unhealthy piece and a
non-default install has no recorded spec to tell it from a broken one.

**Keep `freeside-prelaunch-v1`.** The record gains `until` with
`omitempty` and the `window` group only under `-until`, so an unwindowed
record's bytes are unchanged and the golden stays as it was.

## Refute-First Record

Two fresh-context review rounds tried to prove the window checks wrong.

- **Confirmed, fixed:** the writer expiry rule missed the attempt budget
  and margin; the lineup ignored the routing policy; the Codex reviewer
  was judged as a writer; shadow lines and unresolvable routed
  enrollments counted as candidates; conflicting resets took the
  earliest; a tip of another branch counted; an expired credential named
  a past time instead of "from the start".
- **Allowed by decision:** the budget copy and a non-default macOS install
  (both above); the router's escalated order and one-pool-per-task rule;
  a wardless call site's timeout.
- **Disproved by a check:** a binding error per enrollment is unreachable
  past the store's write validation, so it is named but not tested; an
  unknown reset fails correctly, since the quota park parks nothing
  without one (`engine.quotaParkHold`); the unwindowed record is
  unchanged (the golden).

Revisit when: ward exports its resolved handoff budget; the router's
candidate rules change; the owner wants the image check to read the live
tip; the deputy stops running the executor's conformance pass at start;
or the settings start carrying the executor install's full spec.
