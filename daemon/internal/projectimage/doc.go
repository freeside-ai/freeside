// Package projectimage builds and proves one managed repository's runtime
// image from its exact source commit and trusted verification recipe.
//
// # Apple Container and Registry
//
// The Apple backend relies on these Apple container behaviors:
//
//   - `container image inspect` reports no user field: a runtime probe can't
//     see a changed launch user, so the digest-bound OCI config is the only
//     place to enforce it.
//   - A container with no declared size runs at the 1 GiB default, and
//     `container build` starts the builder at the runtime's own default.
//   - One builder VM runs per host user, in a container `container build`
//     uses and the `container builder` verbs manage.
//   - List output omits labels, so each container's labels come from inspect.
//   - `container run --rm` removes finished containers asynchronously, so a
//     delete after the ownership check can find one already gone.
//   - A stopped container's VM is gone and holds no memory.
//   - Builds reject Containerfiles over 16384 bytes (apple/container#735)
//     before any step runs; the combined Go and Swift render drops full-line
//     comments to fit.
//
// A loopback registry:2 cannot delete a tag without deleting its manifest;
// manifest deletion requires REGISTRY_STORAGE_DELETE_ENABLED at creation, or
// manifest deletes return 405.
//
// # Build Inputs and Failures
//
// Containerfile interpolation uses only builder constants or values passing
// validateRequest's restricted grammar; manifests and exact recipe bytes
// enter via COPY, never instruction text. Callers of ObserveBaseInputs must
// prove the checkout is the intended repository and commit.
//
// A build that fails with ErrInvalidRequest is a host fault, not a repair:
// every such error names the image record or the host's build inputs, never
// the tip's tree, so a repair would send a maintenance task to a repository
// that did not cause it. The publication lane still refuses that one run.
//
// Because refusal records keep only clause names and free text,
// DeriveUpkeepAdoption re-derives an adoption card's exact recipe digest,
// hosts, and Swift manifest digests from the tree at the tip.
//
// A command's Output writer must never return an error: io.MultiWriter stops
// at the first error, failing the command and turning a proof's verdict into
// a runtime fault. A step writer's failingTests takes the lock because a
// runtime past its wait delay may still be writing.
//
// # Go
//
// The Go image pins one Go release and the golangci-lint release from
// .github/workflows/daemon-ci.yml, plus CI's pinned vacuum and shellcheck
// releases, Python, and procps so Freeside's api/ and scripts/ checks run
// offline (BusyBox's ps has no -p). Because procps publishes no upstream
// release binary, it comes from Debian trixie's package and library at a
// fixed snapshot.debian.org timestamp.
//
// The Go launcher runs vacuum, shellcheck, python3, and ps from a fixed
// per-room /tmp tree and execs them, so each keeps the launcher's PID:
// scripts/test-check.sh signals the process group of the PID it started. A
// per-tree root would need the launcher to outlive the tool, and scripts call
// python3 many times. It leaves umask alone because its extraction directory
// is private and recipe tests may assert the modes they create.
//
// A go.mod toolchain directive naming any version except the baked one is
// refused even though GOTOOLCHAIN=local would ignore it: the owner's pin is
// that such a module is not one the image serves.
//
// The Go module reader is a trust boundary: Go reads candidate go.mod and
// go.sum bytes again during a networked build, so anything not positively
// recognized refuses the gate. The warm step fetches every module from the
// one proxy and verifies it against go.sum or the checksum database, so
// go.mod and go.sum choose versions, never sources. The gate checks that
// go.sum pins what go.mod requires and the project declares the proxy,
// leaving content verification to Go.
//
// # Node and npm
//
// The Node launcher owns a project room's npm config because the room passes
// only HOME and LC_ALL and the image may set no ENV. NPM_CONFIG_GLOBALCONFIG
// names the baked npmrc and NPM_CONFIG_USERCONFIG=/dev/null prevents a file
// under HOME from overriding it, so a writer's npm ci reinstalls from the
// baked cache offline instead of failing at the registry. npm prints its
// error last in its output.
//
// The npm lockfile reader is a trust boundary with one rule: anything it does
// not positively recognize in what the candidate changed refuses the gate.
// npm ci trusts an entry's resolved field only while every dependency edge
// reaching it is satisfied by it; a URL, git reference, or path spec matches
// only an entry from that exact source, so npm otherwise re-resolves quietly
// from the spec. An entry with no resolved field is fetched by name and
// version, or by its version when that is a URL. npm splices the fetched name
// from the entry's key, and a hasShrinkwrap entry hands resolution to a file
// inside its tarball.
//
// The lockfile gate checks that each dependency has an entry, not that its
// version satisfies the range; npm re-resolves an unsatisfied edge from the
// default registry, so only controls on the build's own connections bound
// that case. The gate visits entries in sorted key order for a deterministic
// first refusal. An unreadable peerDependenciesMeta marks nothing optional.
// Dependency edges skip a package's own devDependencies (not installed by
// npm) and skip an unreadable dependency map on an entry the base holds byte
// for byte (which npm read the same way before).
//
// # Swift
//
// The Swift image runs download.swift.org's Debian 12 aarch64 archive on the
// trixie agent base, with libraries from a fixed snapshot.debian.org
// timestamp. That timestamp must not predate the agent base's build, or an
// exact-version dependency like libc6-dev on libc6 asks apt for a refused
// downgrade. Plain http to the snapshot is safe because apt verifies every
// index against archive keys; snapshot Release files are past Valid-Until by
// design.
//
// The Swift apt list adapts swift.org's Debian 12 list to trixie names: it
// omits git (in the base) and libpython3-dev (lldb only; trixie lacks its
// soname), and adds the C library headers and zlib that gcc only recommends
// plus libsqlite3-dev for the Freeside app.
//
// The Swift launcher extracts once per room, not per process tree, because
// the multi-gigabyte toolchain takes tens of seconds to unpack. Its git
// config lives in the mirrors directory, so masking mirrors masks the
// redirection and git reaches for the network. The masked probe disables
// SwiftPM's dependency cache because SwiftPM 6.3.1 otherwise reports only a
// failed cache read and drops git's refusal to reach the host, the one
// signal the probe accepts.
//
// Mirror discovery runs in an unshipped build stage because SwiftPM evaluates
// Package.swift and dependency manifests unsandboxed on Linux; mirror scripts
// are written executable because the build runs them. The mirror bake trusts
// nothing in the manifest-written URL list: a crafted line can only change
// which clone serves a fetch, because every checkout must reach the revision
// Package.resolved pins and the room compares Package.resolved with the seed.
// git rewrites URLs by longest matching insteadOf prefix, so a URL that
// begins with another's still reaches its own mirror, and one with no mirror
// fails offline. The retry relies on git removing a failed clone's directory.
//
// Admission and the rebuild gate read fixed paths only, so a candidate adding
// a version-specific Swift manifest fails during room preparation.
//
// # Go and Swift
//
// The Go and Swift path composes the two single paths and adds no pin,
// launcher, or unsupported input. Each path shares its Containerfile
// fragments between its own render and the combined render so they cannot
// drift.
package projectimage
