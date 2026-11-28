# Reach a Named Host's Launcher Over an SSH Socket Forward

Issue #3625, tracker #3462. Tier A (runner containment, credential
injection, client trust of a host). It connects revision 137's Execution
Hosts to the launcher #3623 built: the daemon names another Mac, pins its
host key, and drives that host's launcher through `ssh -N -L` from the
daemon's host, with one gate per host behind the stage driver.

## Decisions

- **OpenSSH's own binaries, not a Go SSH client.** The forward runs
  `/usr/bin/ssh`, and the key work runs `/usr/bin/ssh-keygen` and
  `/usr/bin/ssh-keyscan`. The module has no `golang.org/x/crypto/ssh`, and
  adding it would put a new dependency on a Tier A path to do what the
  system tools already do. The cost is a fixed argv that has to shut off
  every behavior ssh would otherwise take from the account: `-F none`, no
  agent, no control master, `BatchMode`, and a known-hosts file the daemon
  writes. `cordonhost.ForwardArgs` keeps that argv in one place, with each
  option's reason beside it. Paths are quoted inside `-o` values because
  the state directory has a space in it, and a path that could break the
  quoting or expand (`:`, quotes, `%`, `$`, control characters) is
  refused.
- **The host key is trust on first scan, with an optional check.**
  `execution-host add` scans the host's one ed25519 key and pins it. A
  `-host-key-fingerprint` the operator read on the host turns the scan
  into a check, and a mismatch records nothing. Requiring the fingerprint
  was rejected: the operator naming a host on their own network is the
  trust decision, and the fingerprint is printed for comparison either
  way. Once pinned, the known-hosts file holds only that key under the
  host's id as `HostKeyAlias`, so a changed key refuses the connection and
  nothing crosses. The address can't stand in for the host.
- **A fresh id per add.** A host removed and named again gets a new id, so
  its conformance records start empty. Reusing an id by name would let a
  different machine, or the same one after a rebuild, inherit a pass it
  never ran. This settles the #2165 deferral on the side of history: the
  old records stay, under an id nothing reaches.
- **Removal refuses a host that holds a launch.** A launch holds its host
  while it is admitted onto it, queued or dispatched, and has no export
  or outcome. Only that host's launcher can recover the run, so removing
  the host would strand it. A queued admission counts because the running
  daemon still holds the host's gate and would dispatch it there. The store decides this from the admission body, not
  the indexed column alone.
- **One launcher-socket flag for every host, composed at start.** The
  fleet keeps hosts uniform, so `-execution-host-launcher-socket` is one
  path. The daemon composes every named host when it starts; a host named
  while it runs joins at the next start. Live recomposition was rejected
  as more moving parts than the first fleet needs. A host that fails to
  compose is logged and set `unreachable`, rather than failing the
  daemon's start, since the daemon's own host can still work. Setting it
  matters because an earlier start may have cleared it.
- **A down host reads as `unreachable`, other builds included.** The
  observer reads the launcher's hello on every forward change and every
  30 seconds. A failed hello, missing facts, and a build mismatch all set
  `unreachable`; #3112 gives the build case its own state. The client
  refuses another build at the hello, before any token or seed crosses.
- **A dropped forward is a disconnect, not a failure.** A launch whose
  forward drops returns `ErrDetached`, which the stage driver treats as
  retryable recovery with no outcome, and `Started` fails rather than
  answering false while the host is unreachable. Recording a failure would
  offer a retry while the first writer may still be alive.
- **The proof runner moves up to the composition.** `cordonProofs` now
  holds every host's suite and is built once, so `ComposedCordon` lost its
  own `RunScheduled`. Each host joins after its first good hello, and the
  scheduled doctor pass runs every joined host in id order.
- **The daemon's secrets are probed by its own host's suite.**
  `cordon.WithDaemonSecrets` adds the private key as a read target and
  `<state-dir>/hosts` as a socket directory, which both passes probe, so a
  cordoned run on the daemon's host can neither read the key nor connect to
  a forward. The socket directory is created before the probe, so the proof
  doesn't depend on a live forward.

## Revisit When

- A host must join or leave without a daemon restart.
- #3112 adds an `other_build` observation, which replaces the build
  mismatch's `unreachable`.
- #2166 places a launch on a named host. Admission names only the
  daemon's host until then, and checks the daemon's cordon digest; placing
  on another host must bind that host's digest, which its hello carries.
  It must also decide what a released export on a host with no composed
  gate does: today it is refused and quarantined, as on the daemon's host
  with no cordon, where a named host that failed to compose may want a
  retry at the next start instead.
