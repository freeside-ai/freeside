// Package observe renders the operator-facing follow view of one run's
// observation projection (issue #409; contract in issue #394, plan §8). It is
// a pure consumer of the run-observation aggregate: it classifies, formats,
// and paces, and it decides nothing the workflow reads back.
//
// Containment is structural, not a runtime check. The run state this package
// can reach is the observation aggregate plus observedb's bounded lineage,
// admission, and AttentionItem identity projections. None can express a
// writer's stdout, stderr, filesystem, transcript, attention reason, evidence,
// or claims (#394). Nothing here can name a file, start a process, or open a
// socket. containment_test.go pins that import boundary and states where a
// mechanical proof stops and reading the observedb surface takes over.
//
// The follow verb lives here rather than in the command package so its
// containment boundary is a real one: a file in package main can call every
// unexported helper its siblings define, while a package reaches only what it
// imports, and containment_test.go holds this package's imports to a closed
// list with no filesystem, process, or network capability.
//
// Follow's settling read, which exits on a final outcome only once a read
// adds nothing new, absorbs the interleaving within one reconcile pass; it is
// not a durability guarantee. A daemon that crashes between the outcome's
// transaction and a sibling milestone's can append the sibling much later,
// and a later -once shows it.
package observe
