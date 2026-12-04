# Read Antigravity Usage Through the CLI's Account Call

## Bottom Line

The daemon reads an Antigravity enrollment's plan usage by running
`agy usage --json` in a guest of the review image, on the enrollment's home
mounted read-only, under the CLI-held home's read hold and a standing
`usage_reading` approval (#3951). This is the first usage collector that runs
a CLI under a credential, so the collector contract no longer says "an
implementation never refreshes a token". It now says, for a CLI-held store:
the collector writes nothing to the store, and any renewal is the CLI's, in
memory. The contract lives in `daemon/internal/ward/doc.go`, held by
`TestAntigravityUsageCollectorReadsTheHomeReadOnlyAndWritesNothing`.

## Decisions

1. **The renewal question is settled by restating the contract.** The old
   contract (the `UsageCollector` type comment) promised that a collector
   never refreshes a token or writes the auth store. A CLI that renews its
   own sign-in can't keep the first half: on a read-only home it renews in
   memory and writes nothing (spike item 4,
   `devlog/2026-12-02-1100-antigravity-spike.md`). Chose restating the
   promise for a CLI-held store over getting the reading another way. The
   only other route is a token-bearing request of the daemon's own to
   Google's API, which plan §5.4 (Antigravity: A Sign-In the CLI Holds)
   forbids: the daemon never reads, copies, or refreshes that sign-in. No
   supported interface gives the reading without the CLI. The Claude
   collector's promise is unchanged; it makes no request at all.
2. **`agy usage --json` over `agy -p /usage`.** Both exit 0 with no turns
   and no tokens (spike item 12). Chose the subcommand because it is a fixed
   command like the sign-in check's `agy models`, with no prompt route that a
   future CLI could send to a model. ACP is never used: there `/usage` goes
   to the model as a prompt and spends about 10,000 tokens to learn nothing
   (spike items 11 and 12). An answer that reports any turn or token is
   refused, so a CLI change that starts routing the call through a model
   fails the attempt instead of spending quota.
3. **Google's buckets only, by a fixed table.** The answer also reports the
   "Claude and GPT models" group. Chose keeping only `gemini-weekly` and
   `gemini-5h`, mapped to `gemini_weekly` (7 days) and `gemini_five_hour` (5
   hours), over passing every bucket through: a window name may hold only
   `a-z`, `0-9`, and `_`, a window's length must be known, and Freeside runs
   only Google's models on this route (spike item 8). Other buckets are
   named in the attempt's detail. The table matches one spike output (`agy`
   1.5.22), not a published schema, so a renamed bucket drops out and, with
   none kept, the attempt fails.
4. **Signed out is a failed attempt, not a new state.** Chose reporting a
   signed-out home in the failed attempt's detail, naming
   `freesided auth re-enroll`, over a new re-sign-in state or attention item.
   None exists for any enrollment, and the operator already reads the detail
   through `freesided auth refresh-usage`.

## Refute-First Findings

A fresh-context reviewer tried to prove the change wrong. Each finding was
confirmed and fixed before commit:

1. **Rig names were bound but never released.** Each reading binds two
   guest names to the rig manifest, which is capped at 64 KiB, so a
   composed collector would fill it. Fixed: an Antigravity guest releases
   its names once teardown proves them gone, held by
   `TestAntigravityUsageCollectorBindsItsGuestsToTheRigAndReleasesThem`.
2. **A malformed Google bucket read as untracked.** One bad `gemini-5h`
   beside a good `gemini-weekly` succeeded, and the full report then
   dropped the five-hour window. Fixed: a tracked id that doesn't decode
   fails the attempt.
3. **Only `total_tokens` was checked.** Fixed: any non-zero `*_tokens`
   field refuses the answer.
4. **The read hold's end didn't bound the guest.** Fixed: the guest runs
   under a deadline at the hold's expiry, as the review guest does.
5. **A moved generation during the read was untested.** Added the case to
   `TestAntigravityUsageCollectorDiscardsAReadingAfterItsHoldEnds`.

## Not Measured

Whether `agy usage` alone renews an expired sign-in (spike item 12). If it
doesn't, an idle enrollment's reading fails as signed out until a run renews
it. The stand-in tests can't show which; the opt-in live test
`TestLiveAntigravityUsage` can, against a real home.

## Revisit When

- `ReviewAuthModes` admits `cli_held` (#3952): confirm the collector composes.
- The `agy` pin moves past 1.5.22: re-read the bucket ids.
- Google publishes a usage interface that needs no CLI.
