# Recover Codex Usage Snapshots at the Daemon's Start

A daemon killed during a Codex usage read or model list left an access token
on disk, because only a deferred call removed it (#4814). The
[usage reader's note](2026-12-16-0930-codex-usage-reader.md) recorded that gap
and ruled out handing the CLI an anonymous descriptor.

## Decision

Chose a directory the daemon owns, `<state dir>/codex-usage/`, with a lock on
each read's own directory, over sweeping the system temporary directory. The
daemon's start removes every unlocked read directory there.

- **A temporary-directory sweep can't prove ownership.** Any program of the
  same user can create a `freeside-usage-*` name there. The state directory
  belongs to one daemon, and cordoned launches can't read it.
- **A process ID or an age can't prove that a read is over.** The system
  reuses process IDs, and a sleeping Mac stretches a read past any age limit.
  The kernel drops an flock when its holder dies, however it dies.
- **The CLI doesn't inherit the lock.** An orphaned CLI therefore can't block
  recovery. Its sandbox denies writes to `auth.json`, so it can't put the file
  back either.

Recovery removes `home/auth.json` first, and it removes contents only through
the directory handle it checked and locked, so a path swapped after the check
can't redirect it. The emptied directory itself has to go by name, because
macOS has no removal by handle. Recovery first checks that the name still
points to the same directory, then uses a call that removes only an empty
directory. An empty directory swapped in between those two steps would be
lost; that takes a process of the same user, and loses no data. It keeps and logs whatever it can't prove is a private
directory of the daemon's own user.

Recovery runs before the store opens, so a paused, unconfigured, or
crash-looping daemon still removes the token. A failure is logged and doesn't
stop the daemon: refusing to start would leave the token in place too.

## What Remains

- A daemon that never starts again leaves the token until it expires.
- Directories an earlier build left in the system temporary directory need a
  manual check. Nothing proves who owns them.
- Recovery doesn't stop a CLI process that the dead daemon left behind.

Revisit when the Codex CLI can take its access token without a file.
