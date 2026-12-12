// Package signet is the attention service: items, deliveries, conversations,
// client synchronization, and devices. See docs/plan.md §4 (attention model)
// and §5.14 (client synchronization and conversations).
//
// Service owns:
//
//   - the item read model, ClientCommand acceptance (including the discuss
//     transaction), and per-type action policy;
//   - device pairing, revocation, and credential verification
//     (NewRequestAuthorizer);
//   - the delivery pipeline and its ntfy channel (delivery.go, ntfy.go);
//   - the HTTP sync surface: canonical bootstrap, partial resource snapshots,
//     revision heartbeat, and command projection.
//
// Once a handler writes its HTTP status, net/http cannot replace it: a body
// copy error while GET /attachments/{digest} streams a blob cannot be reported
// on the same response, and the handler sets no Content-Length, so clients
// cannot count on detecting a truncated body.
//
// RevisionWaitBound stays under two 60-second client limits: the app's
// staleness threshold (so an idle client records several fresh heartbeats
// before marking itself stale) and URLSession's request timeout. Shutdown
// releases open waits within the daemon's 5-second drain budget; daemon
// composition registers it with http.Server.RegisterOnShutdown.
//
// Injected callbacks run on signet's own paths and must not block:
// FollowUpFiler.Wake, WithImageUpkeepWake, WithRunningWork, and
// WithVerificationProgress. The WithTaskStopGuard guard must call commit
// exactly once and must not wait for provider execution or teardown while
// accepting a Stop or Complete.
//
// The freeside:// notification links ntfy.go builds are parsed by
// app/Sources/FreesideModel/NotificationLink.swift, which rejects every other
// form; change the two together.
//
// work_hours.go imports time/tzdata so time.LoadLocation resolves a client's
// time zone on hosts without a zone database, such as minimal containers.
//
// BlobStore.Has remembers digests it has seen present (from Put or a
// successful stat) and never remembers absence, so a blob another process
// writes into the directory, as freesided submit does, is found on the next
// call. This memo is sound only while no code deletes or prunes a blob; any
// deletion path must evict the removed digest from the memo or drop it.
package signet
