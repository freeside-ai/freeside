// Package signet is the attention service: items, deliveries,
// conversations, client synchronization, and devices.
//
// Lane: signet. See docs/plan.md §4 (the attention model) and §5.14
// (client synchronization and conversations).
//
// The Service owns the item read model, ClientCommand acceptance (including
// the discuss transaction), per-type action policy, device pairing and
// revocation with credential verification (NewRequestAuthorizer), the
// delivery pipeline with its ntfy channel (delivery.go, ntfy.go), and the
// HTTP synchronization surface: canonical bootstrap, partial resource
// snapshots, revision heartbeat, and command projection.
//
// Once a handler has written its status, net/http can't replace it: an error
// while copying the body (as GET /attachments/{digest} streams a blob) can't
// be reported over the same response. The attachment handler sets no
// Content-Length, so a client can't count on detecting the short body.
//
// RevisionWaitBound sits under two client limits: the app's 60-second
// staleness threshold, so an idle client stamps several fresh heartbeats
// before it would call itself stale, and URLSession's 60-second request
// timeout. Shutdown releases open waits inside the daemon's 5-second drain
// budget; the daemon composition registers it with
// http.Server.RegisterOnShutdown.
//
// The functions the composition injects run inside signet's own paths and
// must not block: FollowUpFiler.Wake, the WithImageUpkeepWake wake, and the
// WithRunningWork count. The WithTaskStopGuard guard must call commit
// exactly once and must not wait for provider execution or teardown while
// accepting a Stop.
//
// The freeside:// notification links ntfy.go builds are parsed by
// app/Sources/FreesideCore/NotificationLink.swift, which refuses every other
// form; the two change together.
//
// work_hours.go imports time/tzdata so time.LoadLocation still resolves a
// client's zone on a host with no zone database, such as a minimal
// container.
package signet
