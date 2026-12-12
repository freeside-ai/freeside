# Claude Enrollment on the Host

Issue #4699, Tier A: it accepts, probes, and stores a credential. #4621 gave
Claude setup tokens a host store, and this unit makes that store the only
place a new enrollment writes. The issue and its plan set the shape; the
decisions marked "agent" were made while implementing it.

## Decision

Chose to probe a new token and discover its models by running the pinned
Claude CLI as a host process, over keeping the ward's container probe.

- **The containment is the judgment call's.** Both launches go through
  `claudeinference.Driver`: a private copy checked against its SHA-256, a
  scratch home, the token on its own descriptor, a fixed environment, no
  tools, no MCP servers, and bounded time and output.
- **The egress limit is gone.** The container probe's proxy admitted only
  the provider's API host. A host process has no such limit. Accepted
  because judgment calls already run the same pinned binary with the same
  kind of token, and the daemon fixes the input.
- **A provider failure can't be told from an unreachable provider.** The
  proxy used to report whether the call got through. The refusal message now
  covers both and asks for a rerun; only an authentication refusal says to
  mint a new token.
- **Not a cordoned launch.** `auth add` runs with the daemon stopped, so
  there is no cordon to launch in.

Discovery at daemon start uses the `cordon` setting's CLI, or the `judgment`
setting's when there is no cordon. A daemon with neither skips it and keeps
the last catalogs, because an unpinned CLI would get a token.

## Consequences

- **Each root needs its own `auth add`.** The shared volume used to serve
  every root on the Mac. A host entry belongs to one state directory. Volumes
  that already exist keep working everywhere.
- **A host-only enrollment can't launch in the ward.** The ward mounts the
  volume, and its credential observer refuses an absent one before the agent's
  container is created, so no separate refusal was added. An exit rehearsal's
  new root has no host entry either, so its lineup probe still needs the
  volume.
- **No deletion code.** The container path had to delete a volume holding a
  token after a failure. The host path writes nothing until the probe passes,
  and a rerun replaces the entry left by a failed append, so there is nothing
  to clean up and no path to get wrong.

## Agent Decisions

- **`auth add` requires the `-db` database to sit in `-state-dir`.** A
  mistyped `-state-dir` could replace the only copy of another root's token,
  because roots use the same entry names and a rerun must be able to replace
  an entry. It could also record an enrollment whose token the daemon never
  finds, and the name check then blocks the rerun that would fix it. Every
  supported root keeps `freeside.db` in its state directory.
- **A damaged host entry is corrupt only when no volume remains.** The volume
  is still a valid answer when there is one. An entry the probe can't open is
  a failed observation, not damage, so a permission error never blocks an
  enrollment.
- **Preflight opens the host store read-only.** A check that copied a token
  forward would change the state it reports on.
- **`credential` imports neither `ward` nor `wardstore`.** Codex and
  Antigravity checks come in as functions, which is what lets #4629 remove the
  ward without touching this package.

## Review Findings

The refute-first pass mutated each gate, and a fresh-context reviewer tried to
refute the diff.

- **Confirmed and fixed:** a wrong `-state-dir` with no database in it
  enrolled successfully where the daemon never looks, and no rerun could
  correct it. The first guard refused only another root's directory.
- **Confirmed and fixed:** two entry names that differ only in letter case are
  one file on a default macOS disk, so a second enrollment could replace the
  first one's token. The name check now ignores case.
- **Confirmed and fixed:** an uppercase `-agent-cli-sha256` was reported as a
  changed CLI, and some operator text still named only the volume.
- **Allowed:** `auth add` no longer looks for an existing volume, so a
  leftover volume with the entry's name would be mounted by a launch in the
  ward, which doesn't compare it with the generation's digest. The old token
  must have been enrolled on this host by its operator, the README says to
  pick an unused name, and #4624 ends launches in the ward.
- **Allowed:** preflight and `probe-lineup` pass on a sound host entry even
  when the volume a launch in the ward would mount is gone. Issue #4699 asks
  them to pass without a volume, so the launch itself reports it. The README
  names the command that still checks the volume.
- **Declined:** preflight, `probe-lineup`, and `auth check-volume` check that
  an entry is sound, not that it matches the generation. The old check didn't
  compare a volume with its generation either, and the judgment-role check and
  the credential-integrity probe do compare digests.
- **Declined:** the integrity probe lists an entry that lost one of its two
  files as absent, not corrupt. Only deleting a file by hand leaves that state
  behind a recorded generation, and the next launch refuses it.

Revisit the missing egress limit when a cordon can run without the daemon, or
when the CLI starts contacting hosts other than the provider's at startup.
