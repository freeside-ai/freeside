// Command freeside-signet-dev runs the signet HTTP surface as a test harness
// for the §5.14 real-daemon convergence pass (`freesided` and its operational
// surface stay with plan §10). It binds two listeners: one serves the store,
// service, and request authorizer behind the contract handler; the second
// serves a dev-only control surface for test choreography the contract omits
// (minting pairing codes, checkpointing and restoring through the §5.14
// epoch-rotating restore path, rotating the sync epoch directly, and seeding
// attention items). Both listeners reject non-loopback addresses (plan §5.2),
// and the pairing key is random per process, so nothing served here can
// outlive or leave the host.
//
// Startup prints one readiness line on stdout naming both bound URLs so
// callers never guess ports. Because the control surface is unauthenticated by
// design, it stays in package main rather than internal/signet so the contract
// handler cannot accidentally gain a control route. Restores accept only
// daemon-issued checkpoint names because their raw table copy bypasses
// write-time domain gates. Other control requests build domain values so every
// put runs the domain gates and per-type action policy: an omitted action set
// seeds the type's default offer, while an explicit empty set triggers the
// no-actions refusal.
//
// The ntfy topic key derives every device's private topic, mirroring the
// publish keystore's custody at small scale without importing it:
//
//   - It lives in its own 0600 file disjoint from the store, its sidecars, and
//     its blob and checkpoint trees, which form the backup and workspace-mount
//     surface (plan §5.10, §5.4). Paths are compared case-folded, which
//     over-rejects on case-sensitive volumes.
//   - The key is exactly 32 bytes, so a truncated file reads as corruption
//     rather than a weaker key.
//   - Without a key file, a fresh store uses a per-process key, while a
//     pre-existing store fails closed because a fresh key would strand paired
//     devices. Treating any pre-existing store as potentially paired fails
//     safe by over-refusing an empty one.
//   - Startup resolves the key and validates the checkpoint directory before
//     store.Open creates the database, so a failed setup leaves no store
//     behind to trigger that refusal on the corrected retry.
package main
