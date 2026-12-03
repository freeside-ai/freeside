# Read Tailscale's Addresses Only From Root, and Trim the Daemon's PATH

Issue #3664. Tier A (runner containment). Follows
`devlog/2026-11-26-0350-cordon-manager-path.md`, which put the version
managers' directories on a cordoned run's `PATH` and noted that the daemon
must not resolve its own starts through them.

## Decision

The installed daemon reads this host's Tailscale addresses from a source a
process on its own account can't stand in for, and never looks a program up
on `PATH`:

1. **`tailscaled`'s local API socket.** `daemonshell.readTailscaledIPs`
   connects to `/var/run/tailscaled.socket` and sends
   `GET /localapi/v0/status?peers=false` only when the kernel's credentials
   for the connected peer and the socket file's owner are both uid 0. It accepts the answer only when
   `BackendState` is `Running`, and only addresses in Tailscale's ranges.
   This is how Homebrew's `tailscaled` serves once installed with
   `sudo tailscaled install-system-daemon`, and how Tailscale's open-source
   `tailscaled` serves on macOS.
2. **A root-owned Tailscale CLI, when the socket gives no answer.**
   `daemonshell.chooseTailscaleCLI` tries, in order,
   `/Applications/Tailscale.app/Contents/MacOS/Tailscale` and
   `/usr/local/bin/tailscale`, and returns the link-free path of the first
   one whose file, after following links, is a regular executable owned by
   root that only root can write, in a directory with the same property,
   reached through a link whose directory also has it. The daemon starts
   that returned path. The Tailscale app serves no socket at that path, so
   app hosts take this branch.

When both fail, the reader's error names the socket's failure and each
CLI candidate's refusal, and says to run `tailscaled` as a root system
daemon or install the Tailscale app; the listener's existing wait and
loopback fallback (`listener_tailscale_absent`) carry that text to the card.

The LaunchAgent's `PATH`, and the installer's `daemon_path_env` that checks
it, become `/usr/bin:/bin:/usr/sbin:/sbin`.

## Owner Decision: Homebrew Tailscale Must Keep Working

The issue contract's non-goals left Homebrew's CLI unsupported and the local
API out of scope, and the first version of this PR followed them: a
Homebrew-only host lost its Tailscale listener. On 2026-12-03 the owner
rejected that, because the fleet runs Homebrew Tailscale, and approved
reading the addresses from `tailscaled`'s socket gated on a root peer. That
decision overrides those two non-goals; the issue body is unchanged and an
issue comment records it.

## Why

- **A cordoned run can plant a `tailscale`.** On a shared account a run
  writes `/opt/homebrew/bin` and Homebrew's Cellar (plan §14, Cordoned runs
  on a shared account). No system directory holds `tailscale`, so the old
  `PATH` resolved it from `/usr/local/bin`, `/opt/homebrew/bin`, or the
  app's directory, and the next daemon start ran whatever the run left
  there, unconfined, with the owner's credentials in reach.
- **Three facts together keep a run from answering.** The peer
  credentials name whoever created the listening socket and belong to the
  connection itself, so there is no window between check and use. They
  alone aren't enough: launchd creates a user agent's listening socket as
  root, so such a socket reports uid 0 (the review showed it on this host's
  ssh-agent socket). launchd gives that socket's file to the agent's
  account, so the socket file's owner, also required to be root, refuses
  it. And `/private/var/run` is `root:daemon` `drwxrwxr-x`, with the
  owner's account outside group `daemon`, so a run can't put a socket at
  that path at all; this directory, not the two checks, is the primary
  defense, and the checks refuse what a misconfigured host could let
  through.
- **The socket keeps Homebrew working without starting Homebrew code.**
  Homebrew's `tailscaled` system daemon runs as root from a root-owned
  copy; its `tailscale` CLI stays on the run account's files, so the daemon
  never runs it.
- **Root ownership guards the CLI branch.** A run can't create a root-owned
  file or change a root-only directory, so a check of owner and write bits
  on the file and both directories refuses anything it planted. Starting the
  resolved path, not the candidate, means a link swapped after the check
  isn't followed.
- **The trimmed `PATH` closes the class, not only `tailscale`.** Every
  child the daemon starts inherits it, so no later bare-name start can
  reach a run-writable directory either. The extra entries existed only to
  find `tailscale` (#2083).

## Audit

Programs the installed daemon starts by a bare name, read at `d972ea4d8`
(`git grep -nE 'exec\.(Command|CommandContext|LookPath)\('` over
non-test daemon Go, then each call site's argument), with where each
resolves on the new `PATH`:

- **`tailscale`:** `daemonshell.ReadTailscaleIPs`. Now read from the socket,
  or started by path from the fixed list; it no longer resolves on `PATH`.
- **`git`:** `gitrun`'s and `publish`'s default, the importer, onboarding,
  the Claude driver, the engine's git starts, the Claude conformance check,
  and the host checks. Resolves to `/usr/bin/git` on the sealed system
  volume. `gitrun` points `GIT_CONFIG_GLOBAL` and `GIT_CONFIG_SYSTEM` at
  `/dev/null`, so no configured helper is looked up by name.

Every other start names an absolute path: `host_tools.container`
(validated absolute), the `cordon` and `macverify` system tools, the
`cordonhost` SSH tools, the private Claude CLI copy, the configured agent
CLI and `/bin/sh`, `/bin/bash`, `/bin/zsh` that #3995's approval probe asks
about, and the daemon's own executable. A recipe's commands get the daemon's
`PATH` through `verify.ProcRoom`, which only scenario composition builds.
Operator commands (`deputy`, `preflight`, `rig`, `freeside-image-build`) run
under the operator's shell `PATH` and are out of scope; the deputy's bare
`git` has its own issue (Follow-up: #4006).

## Rejected Options

- **Run Homebrew's CLI.** On the daemon's host the run account owns
  `/opt/homebrew`, so any check that accepted that binary would accept a
  plant. The socket gives Homebrew hosts the same answer without it.
- **Trust the socket by its path's ownership alone.** Checking the socket
  file before connecting leaves a gap between check and connect; the peer
  credentials have none, so the reader requires both.
- **Peer credentials alone.** launchd-created user agent sockets report
  uid 0 (Why).
- **Socket only, no CLI.** The Tailscale app serves no socket at
  `/var/run/tailscaled.socket`, so app hosts would lose their listener.
- **Reorder `PATH` alone.** No system directory holds `tailscale`, so any
  order still resolves it from a run-writable directory.
- **A stored `host_tools.tailscale` setting.** It would still need the same
  ownership check to be safe, and adds a setting the owner must keep right;
  the install locations are fixed by Tailscale.
- **Read the addresses from the host's interfaces.** It removes the start,
  but `100.64.0.0/10` is the shared carrier-grade NAT range, so an address
  there doesn't show Tailscale owns it, which is what the check asks.

## Residuals

- **Local API shape.** The status endpoint is unversioned. The reader uses
  three fields (`BackendState`, `Self`, `Self.TailscaleIPs`) and refuses an
  answer missing them, so a change shows as the loopback card, not a wrong
  address. Checked against this host's Homebrew `tailscaled` on 2026-12-03.
- **Renaming an ancestor directory (CLI branch only).** The check covers
  the file and the two directories holding it and its link, not their
  ancestors, and the daemon starts the path, so the kernel walks it again.
  `/Applications` is `root:admin` and group-writable, so an admin run
  account could rename the app bundle and put its own in place between the
  check and the start; a user-owned `/usr/local` gives the same window for
  `/usr/local/bin`. The check refuses a bundle already replaced, so only
  that window is open, once per start and once a second during the login
  wait. Requiring every ancestor to be root-only would refuse the app's own
  location. macOS App Management protection blocks unapproved processes
  from modifying app bundles, which bounds the `/Applications` case; it was
  not tested here. A host whose `tailscaled` socket answers never reaches
  this branch.
- **ACLs (CLI branch only).** The check reads owner and mode bits, not
  ACLs. Only root or the file's owner can add an ACL to a root-owned file,
  so a run can't add one; a root-installed ACL granting writes would pass
  unseen.
- **A run that can drive `tailscaled`.** The gate proves the answer comes
  from root's `tailscaled`, not that `tailscaled` is on the owner's
  tailnet. A run on an admin account, or one `tailscaled`'s local API grants
  writes, could point it at a control server the run picks, and the daemon
  would then listen on an address in Tailscale's range that the run chose.
  This predates the change (`tailscale ip` read the same state), and the
  daemon's API still requires a paired device's bearer token.
- **A Homebrew `tailscaled` not run as root.** A `brew services` user
  agent serves no root socket, so such a host serves on loopback with the
  card until `tailscaled` runs as a root system daemon. The card's restart
  advice doesn't fit that cause (#4009); its reason text carries the fix.

## Refute-First Findings

A fresh-context reviewer tried to prove each version wrong. The socket
version:

- **Peer uid 0 doesn't mean a root server:** confirmed on this host (a
  launchd-created user agent socket reports uid 0); the reader now also
  requires a root-owned socket file, and Why names the directory as the
  primary defense.
- **The PATH decoy test skipped the CLI branch on a host whose socket
  answers:** confirmed; it now calls the CLI branch directly too.
- **The no-request assertion could race a regression:** the refusal test
  now reads the raw connection to EOF and asserts zero bytes.
- **A run that can drive `tailscaled`:** allowed and predates the change;
  recorded under Residuals.
- **Disproved:** the `xucred` version (0, as `tailscaled`'s socket
  reports), path swaps (root-only directory), fd passing (credentials stay
  with the listener's creator), attacker text in errors, hangs (the reader
  always has a deadline), body size (1 MiB cap, strict single-value
  decode), PATH lookups in the fallback, and the Linux build.

The CLI version:

- **Ancestor rename race:** allowed by the contract, which names the two
  directories the check covers; recorded under Residuals.
- **ACLs unread:** allowed; recorded under Residuals, and the gate's doc
  comment says it reads owner and mode bits only.
- **Choice test failed under plain `go test` on macOS:** confirmed by
  running it (the refusal names the resolved temp path, under
  `/private/var`); fixed.
- **Refusal advice wrong for a Homebrew-cask app:** confirmed; the refusal
  says the App Store and Tailscale's package install the app as root.
- **Children under the trimmed `PATH`:** disproved; `git` resolves to
  `/usr/bin/git`, `host_tools.container` is absolute, and the cordon,
  `claudeinference`, `cordonhost`, `macverify`, and project-image starts set
  their own `PATH`.

## Revisit When

- Tailscale changes the local API's status shape, the macOS socket path, or
  where its macOS installers put the CLI.
- The daemon gains a start by bare name, or its LaunchAgent a `PATH` entry
  outside the system directories.
