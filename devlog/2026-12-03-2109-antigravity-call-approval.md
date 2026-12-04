# A Standing Approval for Each Kind of Antigravity Call

Decision scope: #3946 on tracker #3937. Evidence: the owner's answer on
#3938 (Owner Input 2, 2026-12-02: one standing approval per enrollment,
given at sign-in, checked at each launch), tracker #3937 owner decision 6,
and the [enrollment note](2026-12-03-1152-antigravity-enrollment.md). The
agent chose the mechanisms below while implementing the owner-approved
plan on #3946; the owner can veto any of them before the PR lands.

Every Antigravity call runs on the owner's personal Google plan. The
daemon may start one with no person behind it (a review, a model list, a
usage reading, a proof launch) only when a live approval on the
enrollment's current sign-in names that kind of call. This unit builds the
record, the gate, and the operator's input; no such call exists yet, and
each unit that adds one (#3947, #3950, #3951) calls the gate.

## Owner Decision: One Contract Unit

The plan held on classification: the new domain type and tables are a
contract change, and the issue first said a separate `kind:contract` unit
would land before the gate. The owner settled it in the batch session on
2026-12-03: "It should stay whole." So #3946 stays one unit, classed
`kind:contract`, carrying the gate as the type's first behavioral consumer
(`docs/coordination.md`, Splitting a Unit). No unit needs the type without
the gate, and every dependent waits on the gate anyway. The owner applies
the label.

## The Decisions

**One approval row per sign-in generation, not per enrollment.** The row's
key is the enrollment and the generation it was given at, and the gate
reads only the row for the current generation. Chose this over one row per
enrollment with a generation column because then a stale approval is
simply the wrong key: an approval never matches a later sign-in, with no
comparison to get wrong. Old rows stay as history.

**Kinds in a child table, one row each.** Chose this over a set column
(a comma list or JSON array) because each kind is one fact in one plain
column (`devlog/2026-11-25-2231-store-once-new-tables.md`), and over one
boolean column per kind because phase 2's writer kinds would then need a
table rebuild.

**No `CHECK` list on the kind column.** The Go enum
(`AllAntigravityCallKinds`) is the one registration point, as
`devlog/2026-11-07-1113-enum-columns-go-validation.md` sets for new enum
columns. Every read parses each stored kind, and one kind outside the enum
fails the whole read, never just that kind. That is what the tamper test
pins.

**Recorded in the generation's transaction.** `AppendSignedInGeneration`
appends the generation and records the approval in one internal write, and
it is the only append either Antigravity ward port offers, so no sign-in
records a generation without passing the owner's answer. The record
refuses unless its generation is the enrollment's current one.

**A re-sign-in ends the approval when it takes the lease.** The sign-in
guest may change the home even when it then fails, so the approval the
earlier sign-in gave ends in `BeginReSignIn`'s transaction, and only the
new sign-in's own approval follows. Keeping the approval through a failed
re-sign-in was rejected: the home it approved may no longer be the home
that is signed in. The cost: a refused re-sign-in (a mistyped `-account`)
also ends it. That fails closed, and the owner signs in again.

**`-approve-calls` is required, with `none` as an answer.** The owner
answers explicitly on every sign-in, so no default grants or withholds an
approval silently. `none` records the generation with no approval row.

**The gate is a store read; the ward requires no grant type.** The gate
returns the current generation, so a caller mounts exactly the generation
it was approved for, and its doc comment tells callers to run it in the
read that picks that generation. A grant value the ward would demand
before starting an `agy` guest was weighed and left out: with no caller
yet, its shape would be a guess, and each call unit's review has to check
that its launch calls the gate.

**Withdrawal ends every live approval on the enrollment**, not only the
current generation's. After a re-sign-in there is at most one live row
anyway; ending all of them keeps that true without a special case. The
withdraw command, like re-sign-in, refuses a running daemon.

**A withdrawal time is not ordered against the approval.** `Validate`
accepts a withdrawal earlier than the approval, so a clock that stepped
back can't make an ended approval unreadable; the order guards nothing.

**Adoption gives no approval.** `auth adopt` runs no sign-in, so an
adopted enrollment's calls all refuse until the owner re-signs in.

## Refute-First Results

One fresh-context reviewer read the uncommitted change, asked to find a
call that passes the gate without a live approval on the current sign-in.

- **Confirmed and fixed:** 0161 was missing from the store tests' shared
  migration rewind, so nine head-store migration tests failed with a gap
  in the history. The rewind now drops both tables first.
- **Confirmed and fixed:** the migration added no stored-state corpus set;
  `20261203-78ba59f539c5` is written from the merge base. Two doc comments
  overclaimed (a caller that doesn't exist yet, and the wrong error for an
  approval naming no kind). The gate's refusal of a non-Antigravity
  enrollment had no test. One refusal was asserted at more than one case
  per higher layer, so the ward and re-enroll tests keep one case each, and
  a parser test covers `-approve-calls none`.
- **Allowed:** a re-sign-in the ward refuses before any guest (a mistyped
  `-account`) has already ended the approval, as The Decisions above
  records. It fails closed.
- **Allowed:** the gate refuses an unknown enrollment with `ErrNotFound`
  and a non-Antigravity one with `ErrEnrollmentPairing`, not
  `ErrAntigravityCallNotApproved`. Every error refuses the call, and the
  doc comment names all three.
- **Disproved:** the reviewer found no path that passes the gate. Adoption,
  Codex verification, and the scenario seed append generations with no
  approval, which only refuses. A stale approval can't match, because the
  gate reads the current ordinal. A bad kind rolls back its generation.
  The withdraw command can't race a re-sign-in, because both hold the
  daemon lock.

## Revisit When

- Phase 2 names the writer's kinds: they join the enum and need no
  migration.
- A call unit finds the store read too loose a contract and wants the
  ward to require a grant value before any `agy` guest starts.
