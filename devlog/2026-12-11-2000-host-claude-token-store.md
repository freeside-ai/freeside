# Host Claude Token Store

Issue #4621, Tier A: it stores and reads a credential. This is the storage
half of moving Claude setup tokens off Ward. The owner split host-only
enrollment, the host probe, and the package move into #4699 on 2026-12-11.
The issue and its plan set the shape; the decisions marked "agent" were made
while implementing it.

## Decision

Chose a host directory inside the daemon's state directory,
`<state-dir>/claude-tokens/`, over a new cordon rule or a separate root.

- **The state directory is already denied.** A cordoned run uses the daemon's
  own account, so file modes don't protect a token. `cordon.NewConfig`
  already makes the state directory a protected root. A separate root would
  need its own rule, and forgetting it would expose every token.
- **A `.probe` file proves the denial.** `cordon.Suite` tries to read it on
  every pass, from the first start, whether or not a token is stored. It
  holds no secret.
- **Entries are named by the recorded volume name.** The generation already
  records `AuthStoreVolume`, so no stored record changes and there is no
  migration.
- **An entry keeps the digests its volume read reported.** `auth add`
  records the token's hash, and `auth adopt` records the whole volume's tree
  digest, which the token alone can't reproduce. Without the kept digests, an
  adopted generation would never match and would read its volume forever.
- **The host entry is a verified copy, not the authority.** A read uses it
  only when it matches the digest the generation records. Any other state
  falls back to the volume, checks it as before, and replaces the entry. That
  lasts until #4629 removes the volume reader.

## Agent Decisions

- **The status command opens the store read-only.** `freesided auth
  host-tokens` uses `claudetoken.OpenReadOnly`, which creates nothing, so a
  check can't make a missing store look present.
- **A matching entry must also be a well-formed setup token.** The integrity
  probe and the status command call `runnerio.NewSetupToken`, because a digest
  match alone would pass a token the reader then refuses.
- **The integrity probe gets the store through its observers.** Adding a
  parameter to `NewCredentialIntegrityProbe`, as the plan said, would have
  forced an edit outside the declared paths.

## Accepted Risks

- **Volume damage goes unmarked once a host entry matches.** The contract
  asks for a probe that starts no container in that case. Warded launches
  still mount the volume until #4624, so a damaged volume now shows up as a
  failed launch instead of a refused admission.
- **Every daemon root now holds tokens in files.** They used to sit only in
  the container volume images, which the rule file denies for every daemon. A
  cordon denies its own daemon's state, the default Freeside roots, and the
  roots in `cordon.protected_roots`. Another instance's root that isn't named
  there, such as a deputy's, is readable by a cordoned run. The instruction to
  name those roots existed already; it now guards provider tokens too.

## Review Findings

The refute-first pass mutated each gate, and a fresh-context reviewer tried to
refute the diff.

- **Confirmed and fixed:** the docs didn't state either accepted risk, and two
  risk rows in `docs/plan.md` still called this work pending.
- **Disproved:** dropping the digest match, the volume digest check, the
  record hash check, `O_NOFOLLOW`, the name pattern, the file mode, or the
  kept tree digest each fails a test. Dropping the directory symlink check
  fails none, because the check that the path is a directory refuses the same
  input.
- **Declined:** `freesided preflight` and `probe-lineup` still read the
  volume. The issue keeps them there as a non-goal, so a volume must stay
  while either command reads it.
- **Declined:** a crash between writing and renaming leaves a `.tmp-` file
  that holds a token. It sits in the same denied, owner-only directory as the
  live entries, so it exposes nothing more, and sweeping it would add
  deletion code to a credential store.

Revisit when #4629 removes the volume reader: the host entry then becomes the
only copy, and falling back to the volume stops being a repair.
