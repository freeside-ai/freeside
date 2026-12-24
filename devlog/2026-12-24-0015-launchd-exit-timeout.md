# Set the Daemon's Exit Timeout to launchd's Real Maximum

Chose `ExitTimeOut` 60 over 0, because 0 doesn't do what plan §5.2 wanted.
The owner's decision was a stop with an effectively unlimited wait, and 0 was
meant to express it: the launchd manual describes 0 as no limit.

## What launchd Does

Measured on macOS 27.2 with throwaway user agents:

| `ExitTimeOut` | Timeout `launchctl print` reports | What happened to a slow stop |
|---|---|---|
| 0 | 0 | Killed before its `SIGTERM` handler ran |
| Unset | 5 | Not timed |
| 45 | 45 | Not timed |
| 60 | 60 | A 12-second stop finished |
| 600 | 60 | A 70-second stop was killed at about 60 |
| 86400 | 60 | A 40-second stop finished |

So under 0 every launchd stop of the daemon was a `SIGKILL`, and its shutdown
code never ran. During a prod update on 2026-12-23, launchd logged "Service
did not exit 0 seconds after SIGTERM. Sending SIGKILL." The kill left a
janitor mint hold behind, so the new daemon ran no tasks until the owner
deleted the hold by hand; it would have lasted 69 minutes.
`2026-12-16-0950-janitor-mint-hold-recovery.md` said no shutdown change was
needed; that assumed the shutdown code ran.

## Why 60 Is Enough for This, and Not for Everything

The janitor's mint and revoke are bounded at 30 and 10 seconds, so 60 covers
them. Credential-lease teardown has no bound, so a stop that finds one running
can still be killed. launchd offers no setting that fixes that. An unlimited
wait needs the daemon to stop before launchd is asked to remove it, which
belongs to the work on faster drains.

## Consequences

- **The first update to this build still uses the old timeout.** launchd keeps
  the installed agent's 0 until the new agent is registered, so that one stop
  can strand a hold again.
- **Starting the new daemon now waits for the old one.** With a throwaway app,
  `SMAppService.unregister()` returned at once and `register()` blocked until
  the old process had exited, then succeeded. The app calls it on the main
  actor, so its window can stall for up to 60 seconds during a slow stop.
- **The lifecycle commands wait 90 seconds by default, up from 30.** Otherwise
  `daemon stop` could report a timeout while an ordinary stop was still going.

Revisit when a stop no longer depends on launchd's timeout.
