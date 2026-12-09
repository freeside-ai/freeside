# Give the Pairing Tests a Socket Prefix the Cordon Allows

Issue #4362. Tier A: client authority (`daemon/cmd/freesided/pairing_control.go`)
and runner containment (`daemon/internal/daemoncompose/cordon_backend.go`).

## Bottom Line

A cordoned writer can now run `scripts/check.sh daemon` on Freeside past the
test step. The `cmd/freesided` tests serve their control sockets under
`/tmp/freeside-test-pairing-*`, which the cordon allows; the daemon binary
still serves its socket under `cordon.ControlSocketPrefix`, which the cordon
denies. One `daemoncompose` test now builds its cordon configuration from a
fixture account instead of reading the real `~/.claude`. This meets the
"Revisit when a served project runs Freeside's own tests cordoned" trigger in
`devlog/2026-12-01-1540-cordon-control-socket.md`, and follows the fix that
note named: give the tests their own prefix.

## Decisions

- **The prefix `freeside-test-pairing-`.** It doesn't start with
  `freeside-pairing-`, so the cordon's pattern
  `^(/private)?/tmp/freeside-pairing-` doesn't match it. It stays in `/tmp`
  for the same reason the daemon's does: a longer directory can pass macOS's
  104-byte limit on a socket's address.
- **A test-file `init` over a flag, setting, or environment variable.**
  `newPairingControl` reads an unexported package variable that defaults to
  `cordon.ControlSocketPrefix`, and only `pairing_socket_test.go` reassigns
  it. `go build` leaves that file out, so nothing reaches the daemon binary
  that could move its socket out from under the cordon's denial. The `init`
  also covers the daemon children that re-run the test binary
  (`TestDaemonRecoversAcrossSIGKILL` and its kin).
- **The `~/.claude` test uses the fixture account.** `composeConfiguredCordon`
  split into the account lookup and `composeCordonForAccount`, which the test
  calls with `cordonFixture`'s account. Without this the acceptance couldn't
  pass: validation `lstat`ed the real `~/.claude`, which the cordon denies,
  before reaching the check the case asserts.
- **`scripts/check.sh`'s daemon step order stays `build test vet lint`.**
  Changing it changes CI and every caller of the script. With both failures
  gone, the test step no longer stops a cordoned writer before `vet` and
  `lint`.

## Rejected Options

- **Lift the cordon's denial for test runs.** Rejected because the denial
  exists so a cordoned run can't act as the operator over any daemon's
  socket on the account (#3832); `daemon/internal/cordon/` is unchanged.
- **Move the tests' sockets under `t.TempDir()`.** Rejected because a test
  temp path, under the check's slot directory, can pass the 104-byte limit.

## Refute-First Pass

- **The daemon binary uses the test prefix.** Disproved by a check: the
  reassignment lives only in a `_test.go` file, and
  `TestTheDaemonServesItsControlSocketUnderTheCordonsDeniedPrefix` captures
  the package default before any `init` runs and fails unless it equals
  `cordon.ControlSocketPrefix`.
- **The test prefix matches the cordon's pattern.** Disproved by a check:
  the same test fails if the test prefix starts with the cordon's, and under
  a rule file rendered by `cordon.RenderRules`, `mkdir` under
  `/tmp/freeside-pairing-` was refused while `/tmp/freeside-test-pairing-`
  was allowed.
- **A cordoned run reaches a test daemon's socket.** Allowed by decision:
  test daemons hold only fixture state in temporary directories and no
  credentials, so the socket grants nothing a run doesn't already have.
- **The split changes `composeConfiguredCordon`'s results.** Disproved by
  diff review: the outer function keeps its early return and its lookup
  error's wrap, then passes the same arguments and the looked-up account to
  `composeCordonForAccount`, whose body is the old remainder unchanged. Its
  one production caller (`claude_driver.go`) is untouched.

Revisit when the cordon denies writes or Unix-socket connects in `/tmp`
more broadly than the daemon's prefix: the tests' sockets then need a new
home.
