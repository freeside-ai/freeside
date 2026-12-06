// Command freeside-signet-dev composes the signet HTTP surface into a
// runnable process for the §5.14 real-daemon convergence pass (issue #72):
// store, service, and request authorizer behind the contract handler on one
// loopback listener, plus a dev-only control surface on a second loopback
// listener for test choreography the contract deliberately does not offer
// (minting pairing codes, checkpointing and restoring the store through the
// real §5.14 epoch-rotating restore path, rotating the sync epoch on its own,
// seeding attention items). It is a test harness, not the product daemon:
// `freesided` and its operational surface stay with plan §10. Both listeners
// refuse non-loopback addresses outright (plan §5.2), and the pairing key is
// random per process, so nothing this binary serves can outlive or leave the
// machine that ran it.
//
// One readiness line on stdout is the whole startup protocol: it names both
// bound URLs, so callers never guess ports. The control surface is
// unauthenticated by design, so it lives in package main, never in
// internal/signet, and the contract handler cannot grow a control route by
// accident; it accepts only daemon-issued checkpoint names, since a restore's
// raw table copy bypasses the write-time domain gates. Control requests
// construct their own domain values, so every put still runs the domain gates
// and per-type action policy; an omitted action set seeds the type's default
// offer, while an explicit empty set drives the no-actions refusal.
//
// The ntfy topic key derives every device's private topic, so it lives in its
// own 0600 file disjoint from the store, its sidecars, and its blob and
// checkpoint trees, which are the backup and workspace-mount surface (plan
// §5.10, §5.4). Its custody mirrors the publish keystore at small scale
// rather than importing it. The key is exactly 32 bytes, so a truncated file
// reads as corruption, not a weaker key. Without a key file, a fresh store
// keeps a per-process key, and a pre-existing store fails closed, since a
// fresh key would strand every paired device (#133); a pre-existing store is
// the conservative proxy for one that may hold paired devices, and
// over-refusing an empty one fails safe. The key is resolved, and the
// checkpoint directory validated, before store.Open creates the database, so
// a refused setup leaves no store behind to flip that proxy on the corrected
// retry. Paths are compared case-folded, which over-rejects on a
// case-sensitive volume.
package main
