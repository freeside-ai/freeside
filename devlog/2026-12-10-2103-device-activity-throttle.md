# Throttle Device Activity Writes in Memory

Unit #4558.

## Bottom Line

`Service.recordDeviceActivity` now tracks each device's last accepted touch in
memory under a mutex and skips `s.store.WriteInternal` when less than 5 minutes
(`deviceActivityGranularity`) have elapsed since that touch. The SQL throttle in
`TouchDeviceActivity` stays unchanged as the durable backstop.

## Classification and Extraction to a Tier B File

This unit is Tier A by path because `daemon/internal/signet/device.go` is on the
Client authority Tier A list in `AGENTS.md`, and `recordDeviceActivity` lived
there as the only caller opening the activity write transaction.

Chose to move `deviceActivityGranularity` and `recordDeviceActivity` out of
`daemon/internal/signet/device.go` into a new `daemon/internal/signet/device_activity.go`
file (with one `deviceActivity` field on `Service` in
`daemon/internal/signet/service.go`), rather than adding the throttle inside
`device.go`. Keeping the edit to `device.go` as a pure deletion makes it
mechanically clear that the bearer check, scope gates, and `Revoke` did not
change, and keeps future activity-throttling changes off a Tier A authority
file. Neither the new file nor the new `Service` field grants or checks
authority, so both are Tier B and do not join the Tier A list.
`daemon/internal/signet/http.go` is unchanged.

## Reserve-Before-Write Throttle

Chose to reserve the device's slot in `deviceActivityThrottle.reserve` before
calling `s.store.WriteInternal`, and to release it in
`deviceActivityThrottle.release` on any error, over recording the timestamp only
after `WriteInternal` succeeds. Recording after the write would let concurrent
requests from one device all pass the check and queue multiple SQLite write
transactions while the first is in flight. Reserving under the mutex before the
write keeps concurrent requests inside the 5-minute window to one transaction,
and `release` checks `last.Equal(at)` before deleting so a failed write neither
holds the window nor erases a newer reservation.

`recordDeviceActivity` strips the monotonic clock reading with
`s.now().Round(0)` so the throttle compares wall time, matching the SQL
backstop in `TouchDeviceActivity` (`at.UTC().UnixNano()`). On darwin, Go's
monotonic clock pauses while the Mac sleeps; comparing monotonic readings would
skip the first touch after a long sleep and leave `last_seen_at` stale until
5 awake minutes pass.

## Accepted Restart Risk

After a daemon restart, the in-memory map starts empty, so the first
authenticated request for a device always runs `TouchDeviceActivity`. If that
request lands while the stored `device_activity.last_seen_at` row is less than
5 minutes old, SQLite's `WHERE` clause leaves the row unchanged while `reserve`
still records the request's timestamp in memory. The row then updates on the
first request at least 5 minutes after that one, which can be up to about 10
minutes after the stored timestamp instead of 5. Chose to accept this over
changing `TouchDeviceActivity` to read and return the stored timestamp: it
affects only the `last_seen_at` value shown in the device list, at most once per
device per restart.

## Refute-First Findings

- **The throttle can admit a revoked device:** Disproved by reading the code
  (no test exercises revocation after `recordDeviceActivity` has populated the
  throttle map for that device). `gated` in `daemon/internal/signet/http.go`
  (unchanged) calls `h.admit` before `recordDeviceActivity` and returns when
  `!ok`. `NewRequestAuthorizer` in `daemon/internal/signet/device.go` (whose
  diff only deletes `recordDeviceActivity` and `deviceActivityGranularity`)
  takes only `*store.Store`, reads the credential and device rows from SQLite on
  every request, and requires `device.Status == domain.DeviceActive`. Nothing
  outside `recordDeviceActivity` reads `Service.deviceActivity`.
- **It can skip the first touch after a restart:** Disproved by reading the code
  for persistence across restarts, and by
  `TestHTTPActivityWriteSkippedInsideGranularity` in
  `daemon/internal/signet/device_list_test.go` for a fresh `Service`'s initial
  write (its first request on a newly constructed `Service` fails if `reserve`
  skips writing `LastSeenAt`). By code reading in
  `daemon/internal/signet/device_activity.go`, `deviceActivityThrottle.lastSeen`
  is in-memory only with no startup load and starts `nil` on every new
  `Service`; when no entry exists for a device, `reserve` always returns `true`
  so `TouchDeviceActivity` runs and SQL decides whether the row changes. The
  resulting up-to-10-minute first-update skew after a restart is allowed by
  explicit decision (Accepted Restart Risk, above).
- **A failed write can block touches for 5 minutes:** Disproved by
  `TestHTTPActivityWriteSkippedInsideGranularity` (after a canceled request at
  `t0 + 5m` fails, a live request at `t0 + 5m` must still update `LastSeenAt`,
  which fails if the reservation stayed held) and
  `TestHTTPActivityRecordingFailureDoesNotDenyTheRequest` (two consecutive
  requests for a missing device must both attempt the write and log
  `level=WARN msg="record device activity"`, which fails if the first failure
  throttles the second) in `daemon/internal/signet/device_list_test.go`. In
  `daemon/internal/signet/device_activity.go`, `recordDeviceActivity` calls
  `s.deviceActivity.release(id, now)` on every non-nil `WriteInternal` error.
- **Concurrent requests from one device can open two transactions:** Disproved
  by reading the code in `daemon/internal/signet/device_activity.go`, not by a
  check (no test sends concurrent requests through `recordDeviceActivity`).
  `reserve` records `now` in `t.lastSeen[id]` under `t.mu` before releasing the
  lock and before `s.store.WriteInternal` runs, so a second request for the same
  device inside the 5-minute window acquires `t.mu` afterward, sees
  `now.Sub(last) < deviceActivityGranularity` (including when timestamps arrive
  slightly out of order, giving a negative difference), and returns `false`
  without opening a transaction.

Revisit when a second caller of `TouchDeviceActivity` appears, when a store-side
seam exists ahead of `WriteInternal`, or if `last_seen_at` ever needs tighter
post-restart freshness than the accepted 10-minute worst case.
