# Tokens, Credentials, and Backups Comment Audit

## Bottom Line

The audit of eight Tier A groups (#4074: GitHub tokens outside `publish`,
provider credentials and mint records, backups and restores, rig cleanup,
image scratch cleanup, the live writer transcript, the control-plane seat,
and data-rewriting migrations) gave each of the 1,003 comment blocks in the
64 listed files one disposition. Most rules were already held by a test (611
blocks); 157 blocks needed new tests; 6 false claims are filed; 49 claims
are dropped with a reason; 175 blocks only restate their code. #4076 can
delete these comments once this lands. The mutation check again decided
what counted: an "existing test" row whose mutation survived was rewritten,
either with a new test or with the unheld clause named as dropped.

## Counts

Blocks are `ast.CommentGroup`s in the listed non-test files, excluding tool
directives and the `wardname/doc.go` package doc. Anchors are at `1dc347dc4`.

| Outcome | Blocks |
|---|---|
| Existing test | 611 |
| New test | 157 |
| Moved to doc.go | 4 |
| False claim filed | 7 |
| Dropped with a reason | 49 |
| Restates its code (count only) | 175 |

By group: tokens 455, provider credentials 279, backups 112, rig cleanup 70,
live transcript 48, migrations 20, control-plane seat 18, image scratch 1.
New tests: 135 test functions, each run against a mutation of the rule it
names and failing on an assertion there; every mutation was reverted and the
revert checked with `git diff --quiet`. False claims: #4136, #4137, #4138,
#4139, #4140, #4141. No identifier was renamed.

78 rows hold part of their block and drop the rest. Their evidence names the
dropped clause and why, such as an order no fixture can observe, a race a
deterministic test can't reach, or a guard that needs a tampered row.

## Decisions

- **Partial rows name the dropped clause.** A block often states several
  clauses. Rather than force one outcome over the whole block, a row keeps
  the outcome of the clause a test holds and says "rest dropped: <reason>"
  for the rest. A reviewer can then see exactly which clause #4076 loses.
- **Only facts about outside systems moved to doc.go.** Moved: two GitHub
  facts behind prelaunch's issue read, the Mullvad firewall fact behind the
  rig probe's bind fallback (`cmd/freesided/doc.go`), git's `-c` precedence
  and background maintenance (`gitrun/doc.go`), and SQLite's VACUUM rule
  (`store/doc.go`). Four blocks are wholly moved; the git and Mullvad
  facts sit in blocks whose rules a test already holds, so those rows read
  "existing test" and name the move. Two proposals that described how parts fit inside the
  daemon (the live-transcript adapter and the tailer's lifetime) were not
  moved: they state no outside fact, and the tailer's lifetime restates
  `docs/plan.md` §5.7.
- **Two package docs moved verbatim.** `cmd/freesided` and `projectimage` had
  their package doc outside a `doc.go`, where the strip would delete it. Each
  now has a `doc.go` holding the doc unchanged.
- **One proposed false claim was wrong.** The audit first marked
  `domain/auth_identity.go:51` ("every selection reads and records the cost
  owner") false. Admission records the identity's cost owner on the agent
  binding (`engine/agent_admission.go:1477`), and
  `integration/alternate_agent_retry_test.go` asserts it, so the row is an
  existing test.
- **Ordering, write-avoidance, and memory claims are dropped.** Claims that a
  read happens before a janitor starts, that a no-op tick writes nothing, or
  that the tailer holds bytes only in memory change nothing a test can
  observe without a seam the code doesn't have. Adding seams only to pin them
  was judged not worth it.
- **Equivalent mutants are noted, not tested.** In `githubUnreachable`
  (`daemoncompose/project_readiness.go:693`), the `url.Error` and
  `DeadlineExceeded` disjuncts are redundant because both types are
  `net.Error`, so dropping either changes nothing.

## Method

Six delegated sessions audited disjoint file sets in their own worktrees. The
lead merged their commits, reviewed every "existing test" row whose mutation
survived, and added tests where the rule mattered: preflight's shared writer
credential volume, launch-adapter resolution, and shadow-reviewer arm. A
script mapped every cited test line from each session's head to the PR head
and flagged cited lines that are not assertions; a fresh session corrected
110 such citations.

## Review

Refute-first: `freeside-comment-proof 1dc347dc4 HEAD` passes
`cmd/freesided/main.go` and `projectimage/builder.go` (comment-only), and
reports the four `doc.go` files as added or changed, as expected for edited
package docs, so the unit stays Tier A. Each new test's mutation is the
refuting check for its row.

A fresh-context reviewer confirmed all six false claims and re-ran seven
recorded mutations, each failing on an assertion. It found no blocking
defect. Its findings changed the result in four places:

- **A drop that fault injection could test.** The undo removes its
  checkpoint last (`store/update_undo.go:291`). That was dropped as needing
  fault injection, but an unwritable backup directory makes the removal
  fail, so a test now pins it.
- **A test weaker than its claim.** The runner's environment test checked
  that the base variables were present, not that nothing was inherited. It
  now sets `GIT_DIR` and fails when the variable reaches git.
- **Rule blocks counted as restatements.** A sample of 51 blocks with no row
  held six that state a rule. A full read of the 188 found 13 in all. Each
  now has a row, with one new test (the owner-only checkpoint directory).
- **Consistent reasons for surviving mutations.** A mutation that survives
  became a false claim when the code doesn't do what the comment says
  (#4140, #4141), and a drop when the code does it but no test can observe
  it, such as a read-only attach nothing writes through. Those drop reasons
  now say why.
