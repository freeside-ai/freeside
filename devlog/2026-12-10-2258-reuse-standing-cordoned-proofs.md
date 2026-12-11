# Reuse Standing Cordoned Adapter Proofs Across Restarts

Chose to reuse a cordoned launch's passing adapter conformance row at
start when a package-private host binding file matches the newest row's
generation, adapter digest, and proof time and the bound host's current
cordon configuration digest, over
re-running every cordoned adapter proof on every start with
`-run-conformance`, because restarts for unrelated settings changes
otherwise cost several minutes of live model sessions when nothing the
proof depends on has changed (#4611). Planning set the three reuse rules
and storage shape; implementation and the refute-first pass tightened
binding identity, pre- and post-run host digest matching, and start
error handling.

## The Three Reuse Rules

At start with `-run-conformance`, `CordonAdapterProof.ProveAtStart`
reuses a cordoned launch's proof only when all three rules hold:

1. **The row stands.** The newest `AdapterConformance` row for the
   current adapter digest, `cordoned_host_process`, and that launch
   passed and covers the launch's provable capabilities (the same check
   `ProveHeld` and admission already use). Because the adapter digest
   covers the adapter fragment, launch capabilities, and compiled harness
   pin, a changed fragment or pin finds no standing row.
2. **The daemon bound that row to its host.** When a cordoned launch's
   proof passes, from `ProveAtStart` or `ProveHeld`, and its launched
   candidates ran on exactly one `{host, digest}` pair whose valid
   digest matched before and after the run, the daemon writes a binding
   for `(launch, vendor)` naming that row's `Generation`,
   `AdapterDigest`, `ProvedAt`, the host, and that host's cordon
   configuration digest to `<state-dir>/cordon-adapter-standing.json`. A
   launch whose candidates ran on more than one host or saw a changed
   digest gets no binding.
3. **The host is unchanged.** The bound host is still one of this start's
   proof hosts, and its current `cordoned_host_process` configuration
   digest is known and equals the bound digest.

Anything else (no binding, a missing or unreadable or malformed binding
file, a binding for another launch or vendor, a stale generation or
mismatched adapter digest or proof time, a missing host, an unknown host
digest, or a changed host digest) causes the start to prove that launch
again.

## What The Configuration Digest Covers

The bound digest comes from `runningConfigurationDigestFor` for
`cordoned_host_process` (the same digest admission binds):
`cordon.Backend.ConfigurationDigest()` on the daemon's own host, and the
observer's reported digest on a named host. On the daemon host,
`cordon.Backend.ConfigurationDigest` covers the agent CLI path and
SHA-256 pin, the Codex CLI path and SHA-256 pin, the rendered rule file,
the cordon's paths and limits, the `freesided` binary path and digest,
and held approvals. A replaced CLI binary, a cordon setting change, or a
daemon update changes the digest and forces a fresh proof. An installed
binary that does not match its pin already fails the host's class suite
and closes the host.

## Rejected Options

- **Probing the host CLI's `--version` against the compiled harness
  pin.** Chose the host's cordon configuration digest over a `--version`
  probe because a version string can stay identical across different
  binaries, while the cordon already pins and verifies the CLI binary's
  SHA-256 digest and folds it into the configuration digest.
- **Adding a host or digest column to the adapter conformance row.**
  Chose a package-private file at
  `<state-dir>/cordon-adapter-standing.json` (outside
  `cordon-adapter-conformance/`, where `recover()` rejects unknown files)
  over extending the SQLite table and domain struct because a new column
  would turn a start-only reuse hint into a `kind:contract` change
  across domain types, goldens, and migrations. The file can only narrow
  reuse: a missing, unreadable, or malformed file logs a warning and
  proves again, never grants admission or stops the start.

## Boundaries Left Unchanged

- **Admission does not read the binding.** Admission keeps reading only
  the newest `AdapterConformance` row by adapter digest, class, and
  launch. Reuse only skips a re-proof; it never widens admission.
- **`ProveHeld` does not re-check the binding.** Once the daemon is
  running, `ProveHeld` keeps checking whether the newest row stands (and
  whether `unfinished` marks the launch), without re-checking the host
  binding.

## Refute-First Findings

- **Row id reused after a database restore or update undo matching a
  stale binding (confirmed, fixed).** Because
  `adapter_conformance_records.id` is a SQLite rowid without
  `AUTOINCREMENT`, rolling the table back can reuse an id that the
  standing file still names. Fixed by recording `AdapterDigest` and
  `ProvedAt` alongside `Generation` in each binding, requiring both in
  `valid()`, and requiring all three (`ProvedAt` via `time.Equal`) to
  match the newest row before reuse.
- **Named host configuration digest changing during the proof
  (confirmed, fixed).** A named host's digest reflects its newest hello
  and can change while a proof runs. Fixed by reading the digest both
  before the launch and after the run ends, and recording both values in
  the per-launch observation set so only a run whose pre- and post-run
  digests match and are non-empty can produce a binding.
- **One launch's row-read error stopping every proof at start
  (confirmed, fixed).** An early return from `proveAtStart` on
  `latestAdapterProof` skipped every other launch and left the failing
  launch unmarked. Fixed by logging a warning naming the launch and
  vendor and holding that launch so it is proved as before.
- **Binding naming a host other than the one whose run wrote the row,
  across several hosts or candidates (disproved).** The observation set
  is reset per launch, refused or unconfirmed launches record nothing,
  and observations from two hosts produce a set larger than one and
  write no binding.
- **Interrupted proof reusing an older passing row (disproved).**
  Recovery runs before reuse evaluation and records the interrupted
  run's failure, so the newest row's generation no longer matches any
  older passing binding.
- **Bad binding file skipping a proof (disproved).** Any decode,
  version, validity, or duplicate error drops the whole binding file and
  causes every launch to prove again.

Revisit when cordon instance settings become hot-applied without a daemon
restart (which would allow a host's configuration to change while the
daemon runs), or if a real restart proves again because an input to
`cordon.Backend.ConfigurationDigest` moves across plain restarts.
