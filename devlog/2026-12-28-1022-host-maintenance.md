# Bind Host Maintenance to One Registered Checkout and Attempt

Host enrollment alone says nothing about which checkout an operator wants
to maintain. For #5086 the protected registry identifies each permitted
operation on each checkout. Its opaque identifiers distinguish clones and
worktrees without letting a request select a filesystem path. Updating a
local base needs a separate grant because deleting a merged head gives no
authority to move another ref.

Keep the obligation key stable and put the exact comparison in the payload.
This preserves the attempt budget across a refresh and the original digest
of a legacy record. A legacy payload lacks the comparison required to send
work. The host checks the registration again and consumes the current
attempt once. A fresh connection challenge binds the reply but cannot
prevent a second application after a lost reply by itself.

Use a 16 MiB in-memory limit on bundles from the verified daemon fetch.
This keeps incomplete transfers outside the repository without adding a
staging directory or placing forge credentials on a host. Revisit the cap
if real incremental updates outgrow it. Object and ancestry checks must
precede import (#5087). Durable replay state belongs to #5089.

## Refutation

- Confirmed by tracing the daemon gate that a consistent intent and
  payload alone could describe a different head. The gate now compares
  the head directly with the verified merge, even after rehashing.
- Confirmed that requiring two OIDs prevented inspection after a local
  head was pruned. Report each ref as explicitly absent or at a specific
  OID so a base-only clone can report whether it needs a bundle.
- Stand-ins disproved that a fresh hello revives a consumed attempt or
  that a changed registration, corrupt transfer, or missing prerequisite
  can reach the operation handler.
- Receipt checks rejected a generic cleanup receipt, an already-complete
  claim without evidence, and a base result at the wrong OID. A lost
  reply leaves the attempt unresolved.
- Linux runs the daemon tests as root. Using the test process as the
  registered account would require allowing UID zero. Keep that refusal
  and supply a fixed non-root account through a private lookup in tests.
