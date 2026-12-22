# Tier A Store Code Trusts Its Own Database

Work unit: #4960. Mandatory note: it changes the project's safety policy
and records an owner choice. The rule lives in AGENTS.md (Assurance Tiers,
Tiers); this note records why. It extends "Ratchet, Not Sweep" in
`2026-11-03-1442-assurance-tiers.md`, which put the daemon's database on
the trusted side, and `2026-11-07-1119-tier-b-tamper-ratchet.md`, which
drained these checks from Tier B rows and left Tier A rows out.

## Decision: Extend the Ratchet to Tier A

The owner decided on 2026-12-22 that Tier A store code:

- **Keeps** the re-check of stored authority against current policy, and
  tamper tests where the input is untrusted.
- **Stops adding** tests that edit the daemon's own tables with raw SQL to
  simulate tampering, and column-versus-body cross-checks on those tables.
- **Drains** existing ones only when a unit touches their file.

The reason is the threat model: anything that can edit the database can
replace the daemon, so these tests and checks defend against nothing the
model names. A policy re-check is different. It catches a row the daemon
wrote correctly that current policy no longer allows, which a trusted
database doesn't rule out.

## Defaults Planning Added

These are planning defaults the owner can veto, not owner choices:

- **"Touches" means what it means for Tier B.** A unit that changes a row's
  decode, or what that row's tests assert, removes that row's existing ones.
  Adding `t.Parallel()` or a proven comment-only change doesn't trigger it.
- **A column-versus-body cross-check is narrow.** It compares a stored
  column, even one that names another record, with the same fact in that
  row's own body. A check that rebuilds an
  id or digest, follows a chain, or binds one record to another stays, and
  so do its existing tests.
- **The bar for removing a gate test doesn't drop.** It is still Tier A work
  with a stated reason, and the ratchet is that reason.

## Telling the Two Kinds of Raw-SQL Test Apart

A staleness test often needs raw SQL too, because the current code can't
write an old row. So the rule asks whether the daemon could have left the
row in that state itself. Applied at `0c24a3a7d` in `daemon/internal/store`:

- **Stays:** `TestTrustProfileStaleEncodingRowFailsClosed` inserts a profile
  an older build encoded.
- **Goes when its row is touched:**
  `TestExecutionAdmissionTamperedColumnFailsClosed` changes one column so it
  disagrees with the row's body.
- **Splits by case:** `TestTamperedConformanceRowFailsClosed`. A claim
  beyond the class ceiling could be a row written under an older ceiling, so
  that case stays. An unsorted claim could only come from an outside edit.

Fresh-context review found three kinds of test that question alone would
remove, so the rule keeps the first two by name and widens the question for
the third:

- **A policy re-check whose setup the daemon couldn't leave.**
  `TestPolicyFollowUpFilingApprovalFailsClosed` stores a policy approval
  under a policy that needs a person's card, to prove the read refuses it.
- **A write the schema refuses.** `TestFollowUpFilingLedgerRowsAreAppendOnly`
  runs raw SQL to prove that triggers and constraints refuse it. Those guard
  against the daemon's own bugs, and that ledger keeps an issue from being
  filed twice.
- **A row a newer build wrote.** `TestUndoUpdateRefuses` includes such rows
  to prove that undoing an update refuses to replace the live database.

## Evidence

The counts cover `daemon/internal/store` files whose production sibling is
on the Tier A list as of `0c24a3a7d`, from `b42fe8775` (the commit that
added the tiers note) to `0c24a3a7d`:

- Test files with an `UPDATE <table> SET` or `DELETE FROM` statement rose
  from 21 to 39, and those statements from 190 to 311.
- Uses of `errRowInconsistent` in the production files rose from 145 to 192.

The counts include staleness tests and checks that stay. They show growth,
not how much will drain.

## Rejected Alternatives

- **Leave Tier A out of the ratchet.** The threat model already trusts the
  database, but with no Tier A rule each unit kept adding the checks.
- **Sweep the existing ones once.** Each removal in a Tier A file needs a
  Tier A review to tell a tamper check from a staleness or binding check.
  The unit that changes the row already does that review.

No script enforces the rule. `scripts/check-test-guards.py` exempts Tier A
store tests, so review alone catches a new one.

## Revisit When

Revisit if a removed check would have caught a real bug, or if the database
stops being trusted, such as when something other than the daemon can write
it.
