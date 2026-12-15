# New Pools Start With Unlimited Launches

The owner chose optional launch caps for every provider in #4780. This
supersedes the [one-at-a-time rollout](2026-09-28-1220-identity-limit-rollout.md).
Claude writers can share a read hold since #1585. Requiring an operator edit
before the second task starts no longer protects an exclusive handoff.
Host capacity, memory, quota, and credential gates still apply.

The operator accepts provider concurrency risk. Only two simultaneous
Antigravity runs on one sign-in have been measured. Set a finite cap where
needed. Judgment calls take no launch slot, so each site keeps a positive
limit starting at one to bound bursts independently.

A stored one can be deliberate. Preserve all finite limits and inherit them
when moving an identity. In a merge, any finite limit beats Unlimited.
The [settings contract](2026-12-15-0850-pool-limits-settings.md) preserves
omitted fields, so clearing needs a distinct value. The integer `-1` keeps
the wire type and makes clearing explicit. Level and floor both rise to 8
because older apps assume every value is positive.

Migration 0175 drops the positive-only duplicate column. The JSON body
already supplies every read. Preserving it avoids re-encoding operator
state or creating a revision. Older binaries expect the column and cannot
use the upgraded database.

Revisit when a provider documents a concurrency limit, or when auth or
rate-limit failures follow concurrent launches on one sign-in.

## Refute-First Record

Tier A by the migration, which rewrites stored rows. A check disproved each
attack below, apart from the last two, which are allowed by decision.

- Dropping the column loses a finite limit or changes a pool revision: 0175
  ran on a copy of every stored-corpus database from schema 143 on, and the
  pool and usage observation rows came out identical
  (`TestUnlimitedLaunchMigrationPreservesFinitePoolsAndObservation` keeps the
  case).
- Dropping the column breaks a reference: the same copies passed SQLite's
  foreign-key and integrity checks.
- Launches admitted while a pool is Unlimited escape a finite cap set later:
  admission counts them before it tests the cap, so the next launch waits
  (`TestReviewGateExcludesItsOwnAdmission`).
- A merge that changes neither limit writes a pool revision: no test caught
  this at first, so `TestIdentityCharacterizationTakesTheLowerLimit` now
  checks the revision's time.
- A replayed command ID carries a different limit: `ErrImmutableConflict`
  (`TestPoolLimitReplayAfterAnotherWriter`).
- Allowed: an older binary can't open the upgraded database. It refuses at
  start because the schema is newer than its own.
- Allowed: an older app can't talk to the new daemon, because the
  compatibility floor is 8.

A fresh-context review found no blocker. Its one finding, a plan sentence
that another section still cited, was restored.
