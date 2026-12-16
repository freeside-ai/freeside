# Read Idle Codex Usage Through a Confined Host CLI

The owner brought #1718 forward independently of the Phase 2 execution
driver. Keep the existing collector and sync contracts. The account can
report usage without any reviewer, Ward, or running task.
When execution is gated, preserve the explicit usage inputs or read
the two validated instance sections without loading a project.

## Credential and Network Boundary

Chose a separate Seatbelt profile because the launch cordon permits general
network access. A proxy setting alone would allow direct connections.
The daemon verifies a private executable copy against the configured pin
before staging the snapshot. The enrollment's read hold covers the file
read and the CLI invocation. Open the private, daemon-owned input root
and each child without following symlinks. The file must match the generation digest,
owner, and account. Only the rebuilt access snapshot reaches the CLI.

Codex 0.177.4 omits the bearer on a plaintext loopback usage request.
The relay therefore checks a per-read random path in the private config
and the account header, then builds a fresh HTTPS request with the
verified credentials. It forwards one exact usage GET. No caller-selected
URL, method, headers, redirects, or credentials reach the provider.
Seatbelt restricts TCP to the relay port on localhost. The relay owns both
loopback address families. The CLI needs writable SQLite state, so its
disposable home allows writes except to the snapshot and config.

## Refutation Evidence

On Apple silicon, Codex CLI 0.177.4 had SHA-256
`6d04966587a2a8e4673cb93d1e2ea42c750b272b30abfa03c69e70a32012dd53`.
All credentials and provider replies were synthetic.

- **A successful reply cannot rule out renewal.** With two minutes left,
  the CLI tried the token route and still returned both windows. The relay
  rejected the read. A 430-second probe succeeded with no refresh. A token
  that fell below seven minutes during staging was refused at launch.
  Keep [the spike's](2026-10-05-1743-codex-usage-spike.md) seven-minute
  floor, including a minute each for the deadline and skew.
- **The CLI does make ancillary requests.** The local relay denied account
  and plugin lookups and still received five-hour and weekly readings at
  42% and 5%. The real binary ran against a loopback responder. A separate
  probe executable under the same profile could neither change the
  snapshot, read an external decoy, nor reach another local port.
- **A valid enrollment alone is insufficient.** Store fixtures exercised
  wrong accounts, replaced paths, changed bytes, invalid lifetimes,
  generation mismatch, and a live mutation lease. Coordinator tests use
  a reader stand-in and real storage and sync. The wrong-pin control uses
  the actual CLI file. A sleeping Mac can outlive a read hold before
  its timer fires. Check the absolute deadline at launch and again
  before forwarding the credential. Check each socket write too, since
  the machine may sleep during DNS resolution or the TLS handshake.
- **Collector identity can repeat.** Switching away and back while the
  first read runs leaves the same identity, generation, and empty window
  list. Compare the reassignment epoch inside the write transaction.
- **Throttles outlast CLI failures.** Once the relay records a retry
  delay, retain it even if the CLI then times out or attempts renewal,
  the hold expires, or temporary storage cleanup fails.
- **A percentage cannot prove recovery.** The CLI returned a null
  `ordinaryUsageAllowed` without matching user and account facts. Require
  its verdict on full reads. A denial alongside a full five-hour window
  and a 5% weekly window exhausts only the former. If several windows
  could explain a denial and none is full, fail the attempt instead of
  guessing a reset. Partial updates preserve a refusal only while active.
  The provider may omit duration or reset. Preserve unknown values on
  full reads and carry forward only unexpired resets on partial updates.
  Explicit permission for ordinary usage takes precedence over a rounded
  100% reading. Reject contradictory explicit verdicts.
  Scope a quota alias to its limit ID. Its `normalModelSlug` describes
  the model it resembles and grants no scope over that model. Reject
  identifiers containing the enrolled account or a UUID before sync.
  A workspace credit or spending denial does not establish a window
  reset. Report the cause and retain earlier readings.
- **Rotation can invalidate the recorded digest.** The renewal and
  review paths currently replace the file without appending a generation
  ([integrity decision](2026-10-05-0936-credential-integrity-probe.md),
  #1748). The #1718 contract explicitly refuses mismatches and excludes
  renewal changes. A released mutation lease cannot authenticate the new
  bytes. Fail closed until a matching generation exists.
- **An abrupt kill skips deferred cleanup.** The private directory limits
  exposure to the daemon's account. Normal removal failures fail the read.
  An anonymous descriptor in place of the snapshot failed the CLI read.
  Recovery needs a separate ownership and concurrent-reader design.
  Follow-up: #4814.

Repeat the [offline check](../daemon/README.md#verify-a-cli-pin-offline)
when changing the CLI or sandbox profile. A real subscription comparison
requires separate authorization and was not run.
