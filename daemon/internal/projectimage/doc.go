// Package projectimage builds and proves one managed repository's runtime
// image from its exact source commit and trusted verification recipe.
//
// Facts about Apple container the Apple backend relies on: its image inspect
// report has no user field, so a runtime probe can't see a changed launch
// user, and the digest-bound OCI config is the only place to enforce it. A
// container started without a declared size runs at the runtime's default of
// 1 GiB, and `container build` starts the builder at the runtime's own
// default. The runtime runs one builder VM per host user, in a container that
// `container build` uses and the `container builder` verbs manage. Its list
// output omits labels, so a label is read from each container's inspection.
// `container run --rm` removes a finished container asynchronously, so a
// delete after the ownership check can find it already gone. A stopped
// container's VM is gone and holds no memory.
//
// Facts about the registry:2 image a loopback registry runs: it can't delete
// a tag without deleting the tag's manifest, and manifest deletion is a
// creation-time setting (REGISTRY_STORAGE_DELETE_ENABLED); a registry created
// without it answers a manifest delete with 405. npm prints its error last in
// its output.
package projectimage
