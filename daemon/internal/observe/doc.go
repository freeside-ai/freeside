// Package observe renders the operator-facing follow view of one run's
// observation projection (plan §8). It is a pure consumer: it classifies,
// formats, and paces, and decides nothing the workflow reads back.
//
// Containment is structural rather than a runtime check. The follow verb lives
// here instead of in package main because files in main can call any
// unexported sibling helper, while a separate package reaches only what it
// imports. containment_test.go holds those imports to a closed list with no
// filesystem, process, or network capability. That allowlist is the mechanical
// proof; what observedb's projections can express is checked by reading
// observedb, not by the test. The only run state reachable here is the
// observation aggregate plus observedb's bounded lineage, admission, and
// AttentionItem identity projections; none can express a writer's stdout,
// stderr, filesystem, transcript, attention reason, evidence, or claims.
//
// Follow's settling read exits on a final outcome only after a read adds
// nothing new. That absorbs interleaving within one reconcile pass, not a
// crash across transactions: if the daemon crashes between the outcome's
// transaction and a sibling milestone's, the sibling can land much later and
// show up on a later -once.
package observe
