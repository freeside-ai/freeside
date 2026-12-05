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
package signet
