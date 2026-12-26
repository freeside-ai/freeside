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
// FollowUpFiler.Wake, WithRunningWork, WithJanitorQuiesce, and
// WithVerificationProgress. WithJanitorQuiesce runs only when an update drain
// is in force and nothing else blocks the restart; it starts the quiesce when
// it has to and reports whether one has settled. The
// WithTaskStopGuard guard must call commit exactly once and must not wait for
// provider execution or teardown while accepting a Stop or Complete.
//
// The freeside:// notification links ntfy.go builds are parsed by
// app/Sources/FreesideModel/NotificationLink.swift, which rejects every other
// form; change the two together.
//
// work_hours.go imports time/tzdata so time.LoadLocation resolves a client's
// time zone on hosts without a zone database, such as minimal containers.
//
// BlobStore remembers digests it has seen present (from Put, PutBatch, or a
// successful Has stat) in present and digests confirmed durable after a
// directory sync in durable. Neither memo records absence, so a blob another
// process writes into the directory, as freesided submit does, is found on the
// next call and synced once before durable records it. Both memos are sound
// only while no code deletes or prunes a blob; any deletion path must evict
// the removed digest from both memos or drop them.
package signet
