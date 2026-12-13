# Pinned Check Tools

Issue #4712, Tier A: it changes `daemon/internal/verify/flag.go`, which decides
which candidate changes are flagged as changing their own checks. The issue and
its plan set the shape; the decisions marked "agent" were made while
implementing it.

## Decision

Chose to read the shellcheck, golangci-lint, and vacuum versions from
`mise.toml` and have `scripts/check.sh` enforce them, over trusting whatever a
host has installed. On 2026-12-11 Homebrew moved one host to shellcheck
0.12.0, and the recipe failed candidates that had done nothing wrong.

- **`PATH` first, then mise.** A project-image room has the pinned tools but
  neither mise nor a network, so asking mise first would fail there. The
  version check makes the order safe: a wrong `PATH` binary is never used.
- **The binary's own path, not `mise exec`.** `mise which` names one file that
  `check.sh` can check and then run. The result doesn't depend on the
  cordon's `PATH` order (#3665).
- **No `go run` fallback for vacuum.** It compiled for about seven minutes and
  bypassed the lockfile. A host with neither the pinned vacuum nor mise now
  fails at once.
- **An override stays unchecked.** CI sets all three for binaries it has
  already verified by checksum.

Rejected: installing the pinned versions on each host by hand, because the next
Homebrew upgrade undoes it. Rejected: moving to shellcheck 0.12.0 and fixing
its warnings, because the release after that breaks it again.

## Findings

- **A mise shim can install during a version check.** With mise's shims on
  `PATH`, asking `shellcheck --version` in a checkout that pins a missing
  version installs it, and not in locked mode. `check.sh` asks with
  `MISE_AUTO_INSTALL=0`, so only its locked install can fetch a tool (agent).
- **A shim's version depends on the directory it runs in.** The cordon's `PATH`
  ends with mise's shims. `check.sh` asks for a tool's version in the directory
  it then runs the tool in: `daemon/` for golangci-lint, the repository root for
  the others. shellcheck used to run in the caller's directory (agent).
- **mise reads `.config/miserc.toml` too.** The plan's list of names left it
  out. It can choose which config files mise loads, so it's flagged with the
  others (agent).

## Consequences

- The recipe's digest changes. A ward-mode `prod` refuses the recipe until the
  owner updates `approved_recipe`.
- A host's first run needs the network, once per tool and version.
- A run that can write to mise's install directory could replace a tool for
  later runs. Plan §14 (Cordoned checks on a host) accepts that risk.

Revisit when every room that runs the recipe has mise, because then the `PATH`
step can go.
