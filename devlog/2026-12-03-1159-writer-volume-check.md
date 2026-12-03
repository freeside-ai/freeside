# Check the Writer Credential Volume Before Onboarding (#3984)

Chose a read-only `freesided auth check-volume` that pulls the setup token
out of the volume through `ward.ReadSetupToken` and discards it, called by
`scripts/prod-onboard.sh` before it fetches the base or runs `auth prepare`,
over leaving the volume unchecked until onboarding or a lineup probe trips
on it. During the `#3208` `prod` setup an empty writer volume surfaced only
late: `auth prepare`'s adoption reuses an existing enrollment without
observing the volume (`ward.AdoptClaudeAuth` returns early on
`reuseEnrollment`), so nothing earlier read it.

Source: issue #3984's contract and implementation plan. Companion to #3981,
which landed first; its step 1 validates the config's syntax before DIR
exists, and this check stays in the not-imported block because it needs the
installed daemon and the container runtime, which config validation doesn't.

## Tier A Surface

The new file is `cmd/freesided/auth_check_volume.go`, under the `auth*.go`
entry of AGENTS.md's Tier A Paths, because it brings a stored setup token
into a CLI process's memory. It adds no new way out for the token:

- **Read, not integrity observation.** Chose `ReadSetupToken` over
  `ObserveSetupTokenIntegrity`, which never leaves the volume with the
  token, because only the read runs `ward.NewSetupToken`. The integrity
  proof checks length, so a pasted API key or other non-setup-token text
  would pass it and fail later at launch. The cost is the token in this
  process's memory for the length of the call; the result is discarded
  unread, and `SetupToken` renders as a placeholder under every `fmt` verb
  and JSON.
- **No authorizer.** It passes a nil `RuntimeResourceAuthorizer`, as
  `auth adopt` observes its volume: the command runs outside a rig or a
  daemon, so there is no resource set to bind the observer's container to.
  As with `auth adopt`, an interrupted run can leave the observer's
  container behind; that is not new.
- **No provider call.** A token that passes may be revoked. Live checks
  stay with `auth add`'s probe and `probe-lineup`, which spend a turn.
- **No lock, no `-db`, and no read hold.** `ReadSetupToken` expects its
  caller to hold the identity's shared read hold; this command opens no
  database, so it takes none. It runs beside a running `prod`, since the
  onboarding script checks before its running-daemon stop. A volume
  replaced mid-read can only fail the check, and `auth add` refuses an
  existing volume, so that race needs an operator re-enrolling during
  onboarding; the read writes nothing.

## Refute-First Pass

- **Token bytes through an error: disproved by check.** Every error the
  command returns wraps either a flag error, `exec.LookPath`'s (the CLI's
  name), or ward's, whose `ReadSetupToken` contract is that no error carries
  a byte of the store; `NewSetupToken`'s errors are fixed strings. The unit
  test hands back a token carrying a sentinel on every reader path, error
  paths included, and asserts it reaches none of stdout, stderr, or the
  error; a mutation that put `Token.Reveal()` in the error failed it.
- **Wrong remediation over an existing volume: allowed by decision.** The
  error and the README point to Enroll An Agent Credential and say `auth
  add` creates the volume and refuses one that exists. They print no delete
  command: resolving an existing unusable volume is the operator's.
- **Misleading cause when the runtime, not the volume, fails: allowed by
  decision.** A failure to list volumes or an unpinned exporter image isn't
  `ErrCredentialStoreAbsent`, so it reads "holds no valid Claude setup
  token, or could not be read", followed by ward's error naming the cause,
  and the script's message says the same rather than "enroll it". Telling
  these apart would need ward to type its runtime errors.

Revisit when `ReadSetupToken` changes its no-bytes-in-errors contract, or
when `auth prepare` starts observing the volume itself, which would make
this check redundant.
