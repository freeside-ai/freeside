# Give the Automations Freshness Gate One Injected Clock

For #5131, `SyncCoordinator` and `AutomationsModel` take a `now` closure that
defaults to the system clock. The issue's contract set this shape, and the
implementer followed it.

- **Chose an injected clock over restamping `read_at` before each step.** The
  test failed when a slow Mac took more than 60 seconds between stamping the
  status and sending the last control. Restamping shortens that window but
  doesn't remove it. With a clock the test holds, run time doesn't matter.
- **Chose one clock for both types over one for the model alone.** The gate
  also asks the coordinator whether its last sync is stale. If the coordinator
  stamped that sync from the system clock, a test date would be compared with
  a real one.
- **Chose a plain closure over a `@Sendable` one or a clock protocol,** because
  `AccountUsageModel` already takes its time this way and a main-actor test can
  read its own state from it.

## Refute-First Findings

- **Disproved: the gate decides differently.** The old and new expressions for
  freshness, acceptance, coordinator staleness, and the grant window were
  rebuilt side by side and evaluated at the same instant. They agreed at every
  second from -3,700 to +3,700 around the read time, and just inside and
  outside each 60-second bound.
- **Disproved: the app could run on another clock.** The app never passes
  `now`, both defaults are `{ .now }`, and the coordinator hands its own clock
  to the model.
- **Confirmed: the new expiry test didn't reach the status-age bound.** An
  independent review found that the coordinator went stale at the same instant
  as the status and hid it. The test now syncs the coordinator just before the
  status expires, and it fails if that bound also admits 60 seconds.
- **Allowed: the grant window reads the time once.** It used to read the clock
  separately for each bound and each grant. One reading can't place two bounds
  at different instants. The gap it closes is far shorter than any grant.
- **Allowed: a clock change moves the gate.** `now` is wall time, as before, so
  setting the Mac's clock back can still make old status look fresh. This
  change neither causes nor fixes that.
