# Paired Clients Read the Stored Settings (#3218)

Work unit: #3218, the first of four proposed units toward a client settings
editor. Scope: `api/`, `daemon/`, `app/`, and this note. A `kind:contract`
unit. Tier A by path: the settings stores and `cmd/freesided/settings.go`
(stored run settings), the two `onboard.go` files (onboarding), and
`internal/signet/http.go` (client authority). The
issue records the owner's 2026-11-26 decision that a paired client will edit
a project's authority-carrying sections directly; this unit edits nothing,
and the unit that adds the edit route owns that decision's note.

## Decisions

- **A dedicated `GET /settings` over carrying settings in the bootstrap.**
  Only the settings panes need these records. The bootstrap would carry
  every host path to every client each time one refreshes its cache. The
  route is a partial fetch like `GET /execution-hosts`, so it never marks
  the whole cache current.
- **The appends moved to `WriteTx` over leaving them on `InternalTx`.** The
  rows are now read by a client projection, and `InternalTx`'s rule puts
  such writes where the sync revision advances. Without the move, a client
  would have no signal to read again. The compiler now refuses a settings
  append in a transaction that doesn't bump the revision. Every settings
  write therefore wakes revision waiters, as the execution pause's already
  did.
- **A section's `value` is its stored JSON over a typed schema per
  section.** The daemon validates each value when it is written, and the
  sections change with the daemon's host configuration. Typed schemas would
  make each new section or key a contract change and copy the domain's
  rules into a second place. `section` is a plain string for the same
  reason. An app that edits a section encodes that section's value itself.
- **The read runs no settings gate.** Serving a stored record grants
  nothing: each gate re-checks the record when it uses it. A client must
  also be able to show a record that current policy refuses, so the operator
  can see what to fix.
- **A bad row fails the whole read with a fixed `500`.** The rows are the
  daemon's own (Tier B decode). Serving the readable projects and dropping
  one would show a client a partial record as if it were complete.

## Refute-First Findings

A settings read can leak a credential a section holds, so the pass tried to
get one out. Two fresh-context reviewers, one after the rebase, and the
lead's own trace covered every section, including the four added since
planning (`image_builds`, `agent_base`, `simulator`, `desktop_control`).

- **Disproved by a check:** a field meant for one. Sections hold paths,
  digests, image references, repository ids and slugs, names, counts,
  switches, and durations, and the decoder rejects an unknown key.
  `review.auth_snapshot` names a path, not its contents. An image reference
  can't hold an `@` before its digest, and `build.base_build_ref` can't hold
  one at all.
- **Disproved by a check, and dependent on it:** user information in
  `build.proxy`. The domain's own section rule would accept it; only the
  settings gate (`projectimage.ValidateBuildProxy`) refuses it. Every writer
  of that section, `settings set` and `settings import`, runs the gate
  before it appends, and has since the tables existed. The only writer that
  runs no gate is the execution pause, which writes a fixed enum.
- **Found at the rebase, and fixed:** a writer that landed while this unit
  was open. #3800's no-image onboarding appends `recipe_binding` in the
  transaction that records the inactive trust profile. It runs the same
  gated write as `settings set` and writes only a repository, its id, a
  commit, and a digest. Its whole transaction moved to `Store.Write`, so
  both rows still commit together. A rerun that appends nothing advances
  the revision anyway, which costs a client one needless read.
- **Disproved by a check:** an unpaired or revoked device reading it. The
  route is registered through `h.authenticated`, and the route-table test
  probes it.
- **Disproved by a check:** `Store.Write` changing what an append does. Its
  closed-workflow check loops over state no settings write sets, and the
  other waiter on a revision change, model discovery, only re-checks its own
  gate.
- **Allowed by decision:** free-form values serve whatever the operator
  set. No section has a field meant for a credential, but nothing checks the
  form of `judgment.claude_sha256`, `agent_tree.commit`, or a toolchain
  name, and little limits `build.dns`, the hand-back label, a macOS
  verification slot, or an allowed path. An operator who pasted a secret into one would serve
  it. `set_by` shows the operator's account name on the host, as `freesided
  settings show` does.

## Revisit When

A new section holds a secret, or a new writer appends a section without the
settings gate. Either must keep the value out of this read first.
