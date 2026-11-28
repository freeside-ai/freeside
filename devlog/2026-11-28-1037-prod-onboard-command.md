# Onboard Prod With One Command (#3711)

Chose a resumable script over the deputy's code for taking the installed
daemon from a fresh store to executing one project. The script stops at
each step only the operator can take, and it leaves prod's lifecycle to the
operator. The by-hand procedure in daemon/README.md asked the operator to
derive a settings file, record identities, adopt and commit the agent tree,
compute a digest, onboard, import, and set the switches, each by hand.
Every one of those steps already existed in code the deputy runs.

## Decision

- **Identity recording is `freesided auth prepare`, a stopped-daemon
  subcommand that reuses the deputy's own functions.** It calls the same
  `recordDeputyIdentities` and `deputyIdentities` a deputy start runs, and
  the same tree adoption, which `adoptAgentTree` now splits out of
  `adoptDeputyAgentTree` so a caller can tell a tree mismatch from a
  failure. Rejected: a looser `auth add` the script calls once per
  identity. That would be a second writer of the identity records, with its
  own checks to keep in step with the deputy's: the fixed bindings, the
  refusal of an enabled Claude identity the settings don't name, and the
  Codex store that only `enroll-codex` creates. Reusing the code keeps one
  definition of what a settings file's identities are.
- **The review configuration digest is computed on prod's own path, not
  through preflight.** Prod's start re-gates its review configuration
  against the trust profile (`requireApprovedReviewConfiguration`), and the
  digest depends on the launch as well as the settings: the review
  workspace size and the operating mode. `prodRunLaunch` is now the one
  definition of the installed daemon's launch. `storedExecution` and
  `auth prepare` both call it, so the digest the owner approves at
  onboarding is the digest prod's start requires. A test pins that by
  importing the same settings and reading the digest back through
  `LoadRunSettings` under `storedExecution`'s launch. Rejected: preflight's
  digest, which is computed under the deputy's launch. The two launches
  differ today only in fields the digest doesn't read, so preflight would
  print the same digest until one of them changed, and then prod would
  refuse to start on an approval that looked right.
- **The script never stops, starts, pauses, or resumes prod.** It prints
  `FreesideMac daemon stop`, `FreesideMac daemon start --timeout 30`, or
  `freesided execution resume` as an `approval=` line and exits 3. Prod
  runs under launchd as the operator's installed app, and plan §10 keeps
  its lifecycle with the operator. A script that restarted it would also
  have to own what a failed start leaves behind. Rejected: a `--restart`
  flag. It would put that choice in a flag the operator might pass without
  reading it.
- **Prompt packages come from the installed build's commit.** The script
  copies `prompts/phase-1a` with `git archive` at the app's
  `FreesideBuildCommit`, so prod runs the prompts its own build carries. It
  refuses a `-dirty` or unknown commit unless the config names one. The
  commit is fixed at the first run, so a daemon update during onboarding
  doesn't move the prompts. Refreshing them is upkeep, a non-goal here.

## Refute-First Pass

A fresh-context reviewer read the Go change against the base before the
commit. Outcomes:

- **Confirmed and fixed: `-container-bin` didn't reach adoption.** Adoption
  always ran `container` from PATH, while the image check used the flag.
  The flag is gone. `auth prepare` uses `container` from PATH for both, as
  the deputy does everywhere.
- **Confirmed and fixed: the scratch delete hit a fixed name in a
  directory the operator chose.** The tree comparison removed
  `<out>/agent-tree-scratch` before recreating it. It now runs in a
  directory `os.MkdirTemp` creates under `-out`, and the run removes that
  directory when it ends.
- **Confirmed and fixed: the identity list could look complete when it
  wasn't.** A Claude reviewer on its own identity is enrolled by adoption,
  not recorded. The field is now `recorded_identities`, and its doc comment
  says what it leaves out.
- **Allowed: adoption runs between two lock holds.** Adoption takes the
  lock itself, as `auth adopt` does. If prod starts in that window, the
  digest step refuses the held database, and the script reads that refusal
  as the stop for a running daemon. The run fails closed.
- **Allowed: the digest reflects the settings file, not stored settings.**
  The script runs `auth prepare` before `settings import`, which refuses a
  store that already holds revisions. So the file is what prod will hold.
  Pinning the approval's image and recipe afterward changes no field the
  digest reads.
- **Allowed: the digest test repeats prod's steps rather than calling the
  gate.** It calls the exported functions `composeClaudeDriver` calls, in
  that order, under `storedExecution`'s launch. Calling the gate itself
  needs an onboarded trust profile. Drift there still fails closed: prod's
  start refuses and names the digest.
- **Disproved as gaps: refusal tests at the prepare layer.** The drifted
  binding, unnamed Claude identity, missing Codex store, and exporter image
  refusals are tested where they live, in the deputy's tests. Repeating
  them at this layer would assert one refusal at several layers, which the
  test-shape rules forbid.

## Revisit When

- Prod's launch gains a field the review digest reads that the settings
  file doesn't carry. `prodRunLaunch` then needs that value from somewhere
  `auth prepare` can read it.
- Prod gains a supported way to restart itself on new records. The
  start-approval stop could then become a command the script runs.
