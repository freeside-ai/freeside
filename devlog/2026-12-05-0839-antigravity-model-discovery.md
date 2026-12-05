# Antigravity Model Discovery

Work unit: #3950. Discovery runs `agy models` once per daemon start for
each Antigravity enrollment, keeps only Google's models, and records the
catalog. **The owner replaced the contract's "no catalog, no selection"
rule with a Google-only check** after review showed the strict rule keeps
an Antigravity reviewer from ever starting. Tier A: refute-first findings
are at the end.

## The Output It Decodes

**Chose the spike's `i2-models` stdout as the shape, read as one model per
line: the id and a display name separated by one tab.** The owner approved
posting that output on #3950, and the stand-in test replays it unedited
(`ward/testdata/agy-models-i2.txt`). One guest runs `agy --version`, echoes
a fixed marker line, then runs `agy models`. The version is the first line
before the marker; the list is every line after it. A line that isn't an
id a launch can pass as one option plus a display name, a repeated id (in
any vendor), output that isn't UTF-8, a truncated list, or a list with no
Google model refuses the whole list. Errors name lines by number and never
quote the CLI.

## Google's Models Only

**Chose the lineage rule (`domain.LineageGroupOf`) over a second prefix
list.** `agy` lists Claude models too (spike item 11); the contract admits
none of them through `agy`. The decoder checks every line before it drops
an id outside Google's lineage, so a malformed or duplicate line of any
vendor still refuses the list.

## Effort in the Id

**Chose to read each id's effort from its last segment through #4062's
effort table, not a new table.** #4062 landed the same table this unit's
plan asked for (low, medium, and high to themselves, max to xhigh as a
recorded clamp, harness_default to none), so there was nothing to
reconcile. `AntigravityModelEffort` recognizes a suffix only when the table
produces it, so an id such as `gemini-pro-orchestrator` carries no level
and serves only harness_default.

## An Undiscovered Selection

**The owner chose a Google-only check over refusing every Antigravity
selection without a catalog.** The contract's acceptance asked for the
refusal, so #4062's table couldn't admit another vendor's model before
discovery ran. Review found that it deadlocks: startup resolves the
reviewer's selection (`composeClaudeDriver`) before discovery can run,
`auth prepare` resolves it the same way, and nothing else records an
Antigravity catalog. A first start would fail on every attempt. The
strict rule also contradicted the contract's own "a missing approval
doesn't fail the start", since no approval means no catalog.

With no catalog, an Antigravity selection is checked as if the catalog
listed only its own id: Google's lineage, at the effort the id carries or
harness_default. That keeps the purpose of the refusal (no other vendor's
model through `agy`). Once discovery records a catalog, the catalog
decides, as for every harness.

Rejected:

- **Discover at sign-in,** as Codex `auth add` records a catalog. It keeps
  the strict rule but adds Tier A command scope, runs in the sign-in image
  instead of the review image, and still fails the start without a
  `model_list` approval.
- **Discover before composition.** It keeps the review image but makes
  startup wait on the update drain and execution pause that discovery
  waits out, and on its memory reservation.

The cost: until a catalog exists, a Google id `agy` doesn't list passes
selection and fails at launch. The lineup probe (#4042) is where such an id
is refused at call time.

This fixes only the first start. A recorded catalog that later stops
listing the reviewer's id still fails every start before discovery can
refresh it, for every harness; #4093 tracks that.

## Dispatch

**Chose to key the dispatch on the existing `antigravityReviewerConfigured`
check** (unattended, `-review-auth-mode cli_held`, a review image) that the
usage collector already uses, since the review image is the only `agy`
image the daemon has. Without that reviewer the pass logs one line and
skips. A missing `model_list` approval logs at info as a skip; every other
failure warns, and every failure keeps the last catalog.

## One Held Guest Run

**Chose to extract the usage collector's held-guest sequence into
`runHeldAntigravityGuest` over adding hooks to `AntigravityHome`, which
the plan proposed.** The usage collector landed after the plan was
grounded and already ran the whole gate sequence: the read hold under the
call kind, the writable-mount refusal, the run-settings check, the
rechecks before start and before trusting the answer. A second copy would
be a second approval gate to keep in step.

## Refute-First Findings

- **Confirmed, fixed by the owner's choice above:** the first-start
  deadlock.
- **Confirmed, fixed:** the extraction first wrapped every not-approved
  error, including a recheck's, as the caller's not-approved sentinel. The
  helper now wraps only the acquire's refusal, as the collector did.
- **Disproved by a check:** that the extraction changes the usage
  reading. The hold now ends before the answer is judged, and a failed
  release drops the reading instead of returning it beside the error.
  Judging is pure, and `applyCollection` ignores a result that comes with
  an error (`usagecollect/apply.go`).
- **Disproved by tests:** the home's bytes reach no list, error, or log
  (the home-bytes surface test runs the guest on a marked home); a home
  mounted writable elsewhere is refused; an answer is discarded when the
  hold's window ends or the generation moves; the guest mounts only the
  home, read-only, and is released from the rig.
- **Allowed:** the version is read from stdout. If `agy --version` prints
  elsewhere, every discovery fails with "printed no version" and keeps the
  last catalog; the opt-in live test is what would show it.
- **Allowed:** an approval revoked mid-run logs as a skip at info, like
  one missing at the start: either way the sign-in has no approval.
- **Allowed:** a list with CRLF line ends is refused whole. The recorded
  output uses LF, and refusing is the fail-closed outcome.

Revisit when settings can name an `agy` image (#3952), so discovery no
longer needs an Antigravity reviewer, or when an Antigravity id's effort
stops being its last segment.
