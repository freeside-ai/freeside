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
//
// A refusal record keeps only clause names and free text, so
// DeriveUpkeepAdoption re-derives an adoption card's exact recipe digest and
// hosts from the tree at the tip.
//
// A build that fails with ErrInvalidRequest is a host fault, not a repair:
// every such error names the image record or the host's build inputs, never
// the tip's tree, so a repair would send a maintenance task to a repository
// that did not cause it. The publication lane still refuses that one run.
//
// The caller of ObserveBaseInputs proves that the checkout is the intended
// repository and holds the intended commit.
//
// Every value a Containerfile render interpolates is a builder constant or
// has passed validateRequest's restricted grammar. Manifests and the exact
// recipe bytes enter through COPY, never through instruction text.
//
// A command's Output writer must never return an error: io.MultiWriter stops
// at the first one, and a failed write fails the command, which would turn a
// proof's verdict into a runtime fault.
//
// The Node launcher owns a project room's npm configuration, because the room
// passes only HOME and LC_ALL and the image may set no ENV.
// NPM_CONFIG_GLOBALCONFIG names the baked npmrc and
// NPM_CONFIG_USERCONFIG=/dev/null keeps a file under HOME from overriding it,
// so a writer's npm ci reinstalls from the baked cache offline instead of
// failing at the registry.
//
// The Go image pins one Go release and the golangci-lint release CI pins
// (.github/workflows/daemon-ci.yml), and bakes the vacuum and shellcheck
// releases CI pins, a Python, and procps so Freeside's own api/ and scripts/
// checks run offline; BusyBox's ps has no -p. procps has no upstream release binary, so
// it is Debian trixie's package and library from a fixed snapshot.debian.org
// timestamp.
//
// The Go launcher runs vacuum, shellcheck, python3, and ps from a fixed
// per-room /tmp tree and execs them, so each keeps the launcher's PID:
// scripts/test-check.sh signals the group of the PID it started. A per-tree
// root would need the launcher to outlive the tool, and scripts call python3
// many times. The launcher leaves the umask alone: its extraction directory
// is private, and a recipe's tests may assert the modes they create.
//
// A go.mod toolchain directive naming any version but the baked one is
// refused, though GOTOOLCHAIN=local would ignore it: the owner's pin (#2115)
// is that such a module is not one the image serves.
//
// The Go module reader is a trust boundary: go.mod and go.sum are the
// candidate's bytes, Go reads them again inside the build with network
// access, and anything the reader does not positively recognize refuses the
// gate. The warm step fetches every module from the one proxy and verifies it
// against go.sum or the checksum database, so go.mod and go.sum choose which
// versions are fetched, never where from. The gate checks that go.sum pins
// what go.mod requires and that the project declares the proxy, and leaves
// content to Go.
//
// The npm lockfile reader is the same kind of boundary, with one rule:
// anything it does not positively recognize in what the candidate changed
// refuses the gate. npm ci trusts an entry's resolved only while every
// dependency edge reaching it is satisfied by it; an edge whose spec is a
// URL, git reference, or path is satisfied only by an entry from that exact
// source, so npm quietly re-resolves it from the spec. An entry with no
// resolved is fetched by name and version, or by its version when that is a
// URL. npm splices the fetched name from the entry's key, and a hasShrinkwrap
// entry hands resolution to a file inside its tarball.
//
// The lockfile gate checks that each dependency has an entry, not that the
// entry's version satisfies the range. npm re-resolves an unsatisfied edge
// from the default registry, so only a control on the build's own connections
// bounds that case. The gate visits entries in sorted key order so its first
// refusal is the same on every pass.
//
// An unreadable peerDependenciesMeta marks nothing optional. Dependency edges
// skip a package's own devDependencies, which npm does not install, and an
// unreadable dependency map on an entry the base holds byte for byte, which
// npm read the same way before.
//
// A step writer's failingTests takes the lock because a runtime past its wait
// delay may still be writing.
//
// The Go and Swift path composes the two single paths and adds no pin,
// launcher, or unsupported input of its own. Each path's Containerfile
// fragments are shared by its own render and the Go and Swift render, so the
// two cannot drift.
//
// Apple container builds no Containerfile over 16384 bytes
// (apple/container#735); a larger one fails before any step runs. The Go and
// Swift render drops full-line comments to fit.
//
// The Swift image runs the Debian 12 aarch64 archive from download.swift.org
// on the trixie agent base, with its libraries from a fixed
// snapshot.debian.org timestamp. That timestamp must not predate the agent
// base's build, or an exact-version dependency such as libc6-dev on libc6
// asks apt for a downgrade it refuses. Plain http to the snapshot is safe
// because apt verifies every index against the archive keys; a snapshot's
// Release files are past Valid-Until by design.
//
// The Swift apt list is swift.org's Debian 12 list in trixie's names, less
// git, which the base carries, and libpython3-dev, which serves only lldb and
// whose soname trixie lacks; plus the C library headers and zlib that gcc
// only recommends, and libsqlite3-dev for the Freeside app.
//
// The Swift launcher extracts once per room, not per process tree, because
// the toolchain is several gigabytes and takes tens of seconds to unpack. Its
// git configuration lives inside the mirrors directory, so masking the
// mirrors masks the redirection and git reaches for the network.
//
// The Swift masked probe disables SwiftPM's dependency cache: through it,
// SwiftPM 6.3.1 reports only a failed cache read and drops git's refusal to
// reach the host, the one signal the probe accepts.
//
// Swift mirror discovery runs in a build stage the image does not ship,
// because it evaluates Package.swift and every dependency's manifest, and
// SwiftPM runs manifest code unsandboxed on Linux. The mirror scripts are
// written executable because the build runs them.
//
// The mirror bake trusts nothing in its URL list, which manifest code wrote.
// A crafted line can only change which clone serves a fetch: every checkout
// must reach the revision Package.resolved pins, and the room compares
// Package.resolved with the seed. git rewrites a URL by its longest matching
// insteadOf prefix, so a URL that begins with another's reaches its own
// mirror, and one with no mirror fails offline. The retry relies on git
// removing a failed clone's directory.
//
// Admission and the rebuild gate read fixed paths only, so a candidate that
// adds a version-specific Swift manifest fails in the room's preparation.
package projectimage
