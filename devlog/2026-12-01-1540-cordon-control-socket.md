# Deny Every Cordoned Launch the Daemon's Control Socket

Issue #3832. Tier A: runner containment (`daemon/internal/cordon/`) and client
authority (`daemon/cmd/freesided/pairing_control.go`).

## Decision

The cordon's rule file denies every launch connecting to a Unix socket under
`/tmp/freeside-pairing-` (by `/tmp` and by `/private/tmp`) and writing
anything there. The cordon package owns that parent and prefix
(`ControlSocketParent`, `ControlSocketPrefix`), and the daemon makes its
control socket's directory from them, so the name lives in one place.

The control socket answers any caller on the daemon's account as the
operator: pairing codes, run settings, task submission, and onboarding. Plan
§5.7 denial 4 already said a cordoned run can't reach it
(`devlog/2026-11-20-2237-cordoned-runs.md`, Refute-First Pass), but the rule
file denied sockets only under the protected roots, and the socket sits in
`/tmp`.

## Rejected Options

- **Move the socket under a protected root.** Rejected because a path under
  a state root can exceed macOS's 104-byte limit on a socket's address, which
  is why the socket sits in `/tmp`.
- **Pass the socket's path to the cordon.** Rejected because it denies only
  the sockets the daemon names, not another instance's on the same account,
  and adds a configuration input whose omission silently reopens the hole. A
  fixed prefix in the rule file covers every instance and keeps the rule
  bytes fixed per configuration.
- **Deny the connect alone.** Rejected because a run could rename the
  directory to a name the rule doesn't match and connect there, or unlink the
  socket and bind its own in its place, so the operator's next command talks
  to the run. The write denial refuses both.

## Discovery: Either Denial Refuses a Hard Link

Seatbelt refuses a hard link whose new name it would treat differently from
the old one, so with only the connect denial in place a link of the socket
(or of any file in the directory) to an allowed path is already refused. The
write denial alone refuses it too. The test that removes each denial
(`TestProbeDeniesTheDaemonControlSocket`) asserts this: the link fails only
with both removed. The rename, by contrast, depends on the write denial
alone.

## Refute-First Pass

Each attempt ran against the two rendered rules under `sandbox-exec`, with a
listening socket in a fresh `/tmp/freeside-pairing-*` directory that accepted
the same connects outside the sandbox.

- **Disproved by a check: another spelling of the path.** Connects through
  `/private/tmp/...`, the data volume's firmlink
  (`/System/Volumes/Data/private/tmp/...`), an upper-cased name on the
  case-insensitive volume, `.`/`..` components, a relative path from the
  directory, and a symlink in an allowed directory were all refused.
  Seatbelt matches the resolved path.
- **Disproved by a check: moving or replacing the socket.** Renaming the
  directory (also by firmlink and upper-cased spelling), unlinking the
  socket, binding a new socket in the directory, linking the socket out, and
  changing its mode were all refused.
- **Disproved by permissions: renaming `/tmp` or `/private/tmp`.** Both
  belong to root, so the account can't move them.
- **Allowed by decision: Freeside's own tests under a cordoned run.** Tests
  in `cmd/freesided` that call `newPairingControl` make and dial a socket
  under the prefix, and a cordoned writer or check on the Freeside
  repository would now see them refused. No served project runs them
  cordoned today. If one does, give the tests their own prefix.
- **Allowed by decision: every recorded pass stops declaring.** The rule
  digest changes for every class, so each host needs a new full pass before
  a launch that requires proof runs. That is the intended effect.

The suite now serves a socket in its own fresh directory under the prefix in
both passes, so every pass proves the denial for a socket the rules were
never told about, and the suite removes only the directory `os.MkdirTemp`
returned.

Revisit when the daemon serves its control socket anywhere other than a
`ControlSocketParent`/`ControlSocketPrefix` directory, or a served project
runs Freeside's own tests cordoned.
