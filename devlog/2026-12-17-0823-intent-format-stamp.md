# Compare the Intent Format Before Keeping a Cordoned Run

Chose to give the stage driver's intent its own format stamp, and to keep
running cordoned launches across an update only when that stamp and
`launcher_build` both match, over widening the launcher build to cover
`internal/exec/stage`. Planned in #4664; plan revision 174 (`docs/plan.md`
§5.2 Update drain and §10 Environments). It closes the gap
`devlog/2026-12-11-0941-cordoned-runs-outlive-update.md` accepted (The stage
intent format sits outside the launcher closure).

## Why a Second Stamp

A kept run's intent was written by the old build, and the new build decodes
it strictly. `launcher_build` can't vouch for it: the hash covers only the
host launcher's and the commit-plan check's source. Adding the stage package
to that hash would change every execution host's required build on unrelated
stage edits, and a host on another build is ineligible until the fleet
updates it. Both sides of an update are daemons, so the intent stamp needs no
host to know it.

Each side sends or compares the raw stamps, and all four values must be
nonempty. There is no build-name fallback, as before.

## What Moves the Stamp

`stage.IntentFormat` is a constant, checked by a test against a digest of the
intent's JSON shape: every field's name, options, and type, through nested
types. Deriving it in the test keeps reflection out of production and turns a
shape change into a visible edit of the constant.

- **Any shape change moves it, even one an old intent would survive.** A new
  optional field decodes from an old intent, but an undone update then hands
  the new intent to the old build, which refuses the field. A needless change
  costs one longer wait.
- **A dropped prompt delivery moves it.** The digest lists the accepted
  deliveries, because several have been removed before.
- **A change in accepted values doesn't move it by itself.** A stricter reader
  refuses what an older build wrote, and an older build refuses a value a newer
  one added. Such a change must add a line naming it to the test's
  `intentReaderChanges`, which the digest includes
  (`internal/exec/stage/doc.go`, Intent Format). Named lines, not a counter:
  two branches that both raise a counter from 1 to 2 merge cleanly and give two
  different readers one stamp.
- **A reworded writer prompt is such a change.** The driver renders a run's
  prompt again from the intent's inputs on every read, and quarantines the run
  when the text differs. The run ID and workspace are derived again the same
  way. A test in `internal/exec/claude` pins all three, for implementation and
  specification prompts, and points to `intentReaderChanges`. The other changes
  that doc lists have no such test, so a missed one stays possible.

## Why a New Route, and Old Routes That Keep Nothing

Control payloads decode strictly, so a second field on
`/update-drain/status` would fail against a daemon that has the route but not
the field. The pair goes to `/update-drain/status/v2`.

The older routes now keep no launch, even for a matching launcher build: a
client that sends only that stamp can't vouch for the intent format. For the
same reason a new client never sends the launcher build alone. Against a
daemon without `v2` it reads the older status route with an empty stamp, so
the operator still sees each blocker by ID. The cost is that the first update
to a build with this change waits for every launch.

Revisit when the launcher build covers the stage package, when an update can
decode an older intent format, or when an unnamed reader change quarantines a
kept run.
