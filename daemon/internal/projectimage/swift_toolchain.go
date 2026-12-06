package projectimage

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	swiftToolchainVersion       = "6.3.1"
	swiftToolchainArchiveSHA256 = "41daa682341df209ca7dfe8cc137c6bd1f4bcde47f9ff6d5c66fd83acf6b5dcd"
	swiftToolchainArchivePath   = "/opt/freeside/project-toolchain/swift.tar.gz"
	swiftLauncherPath           = "/usr/local/bin/swift"
	swiftAptSnapshot            = "20261108T000000Z"

	seedPackageSwiftPath    = "/opt/freeside/project-seed/Package.swift"
	seedPackageResolvedPath = "/opt/freeside/project-seed/Package.resolved"
)

var swiftAptPackages = []string{
	"binutils-gold", "gcc", "libc6-dev", "libcurl4-openssl-dev", "libedit-dev",
	"libicu-dev", "libncurses-dev", "libsqlite3-dev", "libstdc++-14-dev",
	"libxml2-dev", "pkg-config", "tzdata", "uuid-dev", "zlib1g-dev",
}

var swiftOfflineRefusal = regexp.MustCompile(
	`(Could not resolve host|unable to access|Failed to connect|Could not read from remote repository)`)

const swiftToolchainLauncher = `#!/usr/bin/busybox sh
set -eu
if [ "${0##*/}" != swift ]; then
	echo "unknown project Swift launcher name: ${0##*/}" >&2
	exit 127
fi
toolchain=/tmp/freeside-project-swift
if [ ! -x "$toolchain/usr/bin/swift" ]; then
	staging=$(/usr/bin/busybox mktemp -d /tmp/freeside-project-swift.XXXXXX)
	/usr/bin/busybox gzip -dc /opt/freeside/project-toolchain/swift.tar.gz |
		/usr/bin/busybox tar -xf - -C "$staging" --strip-components=1
	/usr/bin/busybox mv -T "$staging" "$toolchain" 2>/dev/null ||
		/usr/bin/busybox rm -rf "$staging"
	if [ ! -x "$toolchain/usr/bin/swift" ]; then
		echo "project Swift root is incomplete" >&2
		exit 126
	fi
fi
export GIT_CONFIG_GLOBAL=/opt/freeside/swiftpm-mirrors/gitconfig
exec "$toolchain/usr/bin/swift" "$@"
`

func swiftPrepareScript(packageDir string) string {
	return "#!/usr/bin/busybox sh\nset -eu\n" + swiftPrepareBody(packageDir)
}

func swiftPrepareBody(packageDir string) string {
	unsupported := swiftUnsupportedEntries(packageDir)
	for index, entry := range unsupported {
		unsupported[index] = "'" + entry + "'"
	}
	return `package_dir='` + cmp.Or(packageDir, ".") + `'
if ! /usr/bin/busybox cmp -s "$package_dir/Package.swift" /opt/freeside/project-seed/Package.swift ||
	! /usr/bin/busybox cmp -s "$package_dir/Package.resolved" /opt/freeside/project-seed/Package.resolved; then
	echo "project Swift package manifests differ from the baked image inputs" >&2
	exit 42
fi
for entry in ` + strings.Join(unsupported, " ") + ` "$package_dir"/Package@swift*; do
	if [ -e "$entry" ] || [ -L "$entry" ]; then
		echo "project contributes unsupported Swift input $entry" >&2
		exit 42
	fi
done
manifest=$(/usr/bin/busybox mktemp /tmp/freeside-swift-manifest.XXXXXX)
swift package dump-package --package-path "$package_dir" >"$manifest"
if ! jq -e '[.dependencies[] | select(has("fileSystem"))] | length == 0' "$manifest" >/dev/null; then
	echo "project Swift package declares a local path dependency" >&2
	exit 42
fi
/usr/bin/busybox rm -f "$manifest"
swift package resolve --package-path "$package_dir" --only-use-versions-from-resolved-file
if ! /usr/bin/busybox cmp -s "$package_dir/Package.resolved" /opt/freeside/project-seed/Package.resolved; then
	echo "project Swift package resolved differently from the baked mirrors" >&2
	exit 42
fi
`
}

func swiftMaskedProbe(packageDir string) []string {
	return []string{
		"swift", "package", "resolve", "--package-path", cmp.Or(packageDir, "."),
		"--only-use-versions-from-resolved-file", "--disable-dependency-cache",
	}
}

func swiftSnapshotSources() string {
	return strings.Join([]string{
		"deb http://snapshot.debian.org/archive/debian/" + swiftAptSnapshot + "/ trixie main",
		"deb http://snapshot.debian.org/archive/debian/" + swiftAptSnapshot + "/ trixie-updates main",
		"deb http://snapshot.debian.org/archive/debian-security/" + swiftAptSnapshot + "/ trixie-security main",
	}, "' '")
}

func swiftAptInstall(packages string) string {
	return `set -eux; \
	apt_dir=$(mktemp -d /tmp/freeside-swift-apt.XXXXXX); \
	mkdir "$apt_dir/parts"; \
	printf '%s\n' '` + swiftSnapshotSources() + `' > "$apt_dir/sources.list"; \
	set -- -o "Dir::Etc::SourceList=$apt_dir/sources.list" \
		-o "Dir::Etc::SourceParts=$apt_dir/parts" -o Acquire::Check-Valid-Until=false; \
	apt-get "$@" update; \
	DEBIAN_FRONTEND=noninteractive apt-get "$@" install -y --no-install-recommends ` + packages + `; \
	rm -rf "$apt_dir" /var/lib/apt/lists/*`
}

func renderSwiftContainerfile(request Request, recipeDigest domain.Digest) string {
	return fmt.Sprintf(`# Generated runtime artifact for %s at %s.
# It deliberately contributes no ENV, WORKDIR, ENTRYPOINT, CMD, USER, or
# VOLUME: project images pass the same ward realized-shape gate as agent bases.
ARG BASE_IMAGE
ARG PROJECT_TOOLCHAIN_BASE_IMAGE=%s
`, request.Repository, request.CommitSHA, nodeToolchainBaseImage) +
		swiftToolchainArgs() + "\n" +
		swiftToolchainStage("project-toolchain") + "\n" +
		swiftRuntimeStage("project-toolchain", "toolchain-launcher") + "\n" +
		swiftDiscoveryStage() + `
FROM project-swift-runtime

ARG BASE_DIGEST
ARG PROJECT_REPOSITORY
ARG PROJECT_REPOSITORY_ID
ARG PROJECT_COMMIT
ARG PROJECT_RECIPE_DIGEST
` + swiftFinalArgs + "\n" +
		swiftMirrorsBake() + "\n" +
		swiftSeedCopy +
		fmt.Sprintf("COPY recipe.json %s\nCOPY prepare %s\n", ward.ProjectRecipePath, PreparationPath) + `
LABEL org.opencontainers.image.title="freeside-project-image" \
	ai.freeside.base.digest="${BASE_DIGEST}" \
` + swiftLabels + projectLabels +
		"# Bound recipe digest: " + string(recipeDigest) + "\n"
}

func swiftToolchainArgs() string {
	return fmt.Sprintf(`ARG PROJECT_SWIFT_VERSION=%s
ARG PROJECT_SWIFT_SHA256=%s
ARG PROJECT_SWIFT_APT_SNAPSHOT=%s
ARG PROJECT_SWIFT_APT_PACKAGES="%s"
`, swiftToolchainVersion, swiftToolchainArchiveSHA256, swiftAptSnapshot, strings.Join(swiftAptPackages, " "))
}

func swiftToolchainStage(stage string) string {
	return `# Verification toolchains belong to the project image, not the provider base.
# This stage downloads and verifies the exact Swift archive independently. The
# final image carries those compressed bytes plus a fixed launcher, so
# host-side provenance can hash the runtime source instead of trusting an
# extracted tree. The archive runs only beside the libraries the runtime stage
# installs, so the runtime stage proves the version.
FROM ${PROJECT_TOOLCHAIN_BASE_IMAGE} AS ` + stage + `

ARG PROJECT_SWIFT_VERSION
ARG PROJECT_SWIFT_SHA256

RUN ` + swiftAptInstall("ca-certificates curl") + `

RUN set -eux; \
	mkdir -p /opt/freeside/project-toolchain; \
	curl -fsSLo /opt/freeside/project-toolchain/swift.tar.gz \
		"https://download.swift.org/swift-${PROJECT_SWIFT_VERSION}-release/debian12-aarch64/swift-${PROJECT_SWIFT_VERSION}-RELEASE/swift-${PROJECT_SWIFT_VERSION}-RELEASE-debian12-aarch64.tar.gz"; \
	echo "${PROJECT_SWIFT_SHA256}  /opt/freeside/project-toolchain/swift.tar.gz" | sha256sum -c -
`
}

func swiftRuntimeStage(toolchainStage, launcher string) string {
	return `# The Swift runtime both later stages start from.
FROM ${BASE_IMAGE} AS project-swift-runtime

ARG PROJECT_SWIFT_VERSION
ARG PROJECT_SWIFT_APT_PACKAGES

COPY --from=` + toolchainStage + ` /opt/freeside/project-toolchain/swift.tar.gz ` + swiftToolchainArchivePath + `

# The shared libraries the toolchain links and the headers a build compiles
# against, from the pinned snapshot.
RUN ` + swiftAptInstall("${PROJECT_SWIFT_APT_PACKAGES}") + `

# Clear the launcher path with the base's own already-trusted static BusyBox
# before the COPY, so COPY lands a fresh regular file and never writes
# through a symlink an approved base may carry there (the Node path's #518).
RUN ["/usr/bin/busybox", "rm", "-f", "` + swiftLauncherPath + `"]
COPY ` + launcher + ` ` + swiftLauncherPath + `

RUN set -eux; \
	swift --version 2>&1 | grep -F "Swift version ${PROJECT_SWIFT_VERSION} (swift-${PROJECT_SWIFT_VERSION}-RELEASE)"; \
	rm -rf /tmp/freeside-project-swift*
`
}

func swiftDiscoveryStage() string {
	return `# Discovery evaluates Package.swift and every dependency's manifest, as any
# resolve does, and resolves the closure Package.resolved pins through the
# build proxy; it builds and tests nothing. It lists every repository that
# resolve cloned, submodules included, mirrors them, and proves a fresh
# resolve succeeds from the mirrors alone with every proxy pointed at a
# closed port. Manifest code runs unsandboxed, so this stage never ships:
# only its URL list leaves it.
FROM project-swift-runtime AS project-swift-discovery

` + swiftSeedCopy + `COPY bake-swift-mirrors ` + swiftMirrorBakePath + `
COPY discover-swift-mirrors ` + swiftMirrorDiscoveryPath + `
RUN ["/usr/bin/busybox", "sh", "` + swiftMirrorDiscoveryPath + `"]
`
}

const swiftFinalArgs = `ARG PROJECT_SWIFT_VERSION
ARG PROJECT_SWIFT_SHA256
ARG PROJECT_SWIFT_APT_SNAPSHOT
ARG PROJECT_SWIFT_APT_PACKAGES
`

func swiftMirrorsBake() string {
	return `# The shipped mirrors are cloned again here, from the URL list, by a script
# that validates it and runs no project or dependency code. The list is read
# through a bind mount, never copied, so nothing manifest code wrote in the
# discovery stage, a directory or setuid file in the list's place included,
# becomes part of the image. The fresh verification workspace hydrates
# offline from the mirrors through the image-owned preparation helper, under
# the launcher's insteadOf redirection.
COPY bake-swift-mirrors ` + swiftMirrorBakePath + `
RUN --mount=type=bind,from=project-swift-discovery,source=` + swiftMirrorURLsPath + `,target=` +
		swiftMirrorListMount + ` ["/usr/bin/busybox", "sh", "` + swiftMirrorBakePath + `", "` +
		swiftMirrorListMount + `"]
`
}

const swiftSeedCopy = "COPY Package.swift Package.resolved /opt/freeside/project-seed/\n"

const swiftLabels = `	ai.freeside.project.toolchain.swift.version="${PROJECT_SWIFT_VERSION}" \
	ai.freeside.project.toolchain.swift.archive-sha256="${PROJECT_SWIFT_SHA256}" \
	ai.freeside.project.toolchain.swift.apt-snapshot="${PROJECT_SWIFT_APT_SNAPSHOT}" \
	ai.freeside.project.toolchain.swift.apt-packages="${PROJECT_SWIFT_APT_PACKAGES}" \
`

func stageSwiftInputs(contextDir, sourceDir, packageDir string) error {
	pkg := sourceDir
	if packageDir != "" {
		for _, segment := range strings.Split(packageDir, "/") {
			pkg = filepath.Join(pkg, segment)
			info, err := os.Lstat(pkg)
			if errors.Is(err, os.ErrNotExist) || (err == nil && !info.IsDir()) {
				return fmt.Errorf("swift package directory %s is not a directory at the commit", packageDir)
			} else if err != nil {
				return fmt.Errorf("inspect swift package directory %s: %w", packageDir, err)
			}
		}
	}
	for _, name := range swiftUnsupportedEntries(packageDir) {
		present, err := entryExists(filepath.Join(sourceDir, filepath.FromSlash(name)))
		if err != nil {
			return fmt.Errorf("inspect unsupported Swift input %s: %w", name, err)
		}
		if present {
			return fmt.Errorf("source contains unsupported Swift input %s", name)
		}
	}
	entries, err := os.ReadDir(pkg)
	if err != nil {
		return fmt.Errorf("list swift package directory: %w", err)
	}
	for _, entry := range entries {
		if isSwiftVersionSpecificManifest(entry.Name()) {
			return fmt.Errorf("source contains unsupported Swift input %s", path.Join(packageDir, entry.Name()))
		}
	}
	for _, name := range []string{"Package.swift", "Package.resolved"} {
		if err := copyRegularFile(
			filepath.Join(pkg, name), filepath.Join(contextDir, name), maxManifestBytes,
		); err != nil {
			return fmt.Errorf("copy %s from exact commit: %w", path.Join(packageDir, name), err)
		}
	}
	resolved, err := os.ReadFile(filepath.Join(contextDir, "Package.resolved")) //nolint:gosec // G304: fixed manifest name inside the private build context
	if err != nil {
		return fmt.Errorf("read baked Package.resolved: %w", err)
	}
	if err := checkSwiftPackageResolved(resolved); err != nil {
		return fmt.Errorf("%s: %w", path.Join(packageDir, "Package.resolved"), err)
	}
	for name, script := range map[string]string{
		"discover-swift-mirrors": swiftMirrorDiscovery, "bake-swift-mirrors": swiftMirrorBake,
	} {
		if err := os.WriteFile(filepath.Join(contextDir, name), []byte(script), 0o700); err != nil { //nolint:gosec // G306
			return fmt.Errorf("write Swift mirror script %s: %w", name, err)
		}
	}
	return nil
}

func swiftUnsupportedEntries(packageDir string) []string {
	return []string{
		path.Join(packageDir, ".swiftpm/configuration/mirrors.json"),
		path.Join(packageDir, ".swiftpm/config"),
	}
}

func isSwiftVersionSpecificManifest(name string) bool {
	return strings.HasPrefix(name, "Package@swift")
}

func swiftUnsupportedResolvedInput(packageDir string) string {
	return path.Join(packageDir, "Package.resolved") + " with an unsupported pin"
}

type swiftPackageResolved struct {
	Version int        `json:"version"`
	Pins    []swiftPin `json:"pins"`
}

type swiftPin struct {
	Identity string `json:"identity"`
	Kind     string `json:"kind"`
	Location string `json:"location"`
	State    struct {
		Revision string  `json:"revision"`
		Branch   *string `json:"branch"`
	} `json:"state"`
}

var gitRevisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

func checkSwiftPackageResolved(resolved []byte) error {
	var file swiftPackageResolved
	if err := strictjson.DecodeAllowingUnknownFields(
		resolved, &file, strictjson.RejectInvalidUTF8, maxManifestBytes,
	); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	if file.Version != 2 && file.Version != 3 {
		return fmt.Errorf("version %d is unsupported; only versions 2 and 3 are", file.Version)
	}
	for _, pin := range file.Pins {
		switch {
		case pin.Kind != "remoteSourceControl":
			return fmt.Errorf("pin %q has kind %q; only remoteSourceControl is supported", pin.Identity, pin.Kind)
		case !strings.HasPrefix(pin.Location, "https://") ||
			strings.ContainsFunc(pin.Location, func(r rune) bool { return r <= ' ' || r == 0x7f }):
			return fmt.Errorf("pin %q location %q is not an https URL", pin.Identity, pin.Location)
		case pin.State.Branch != nil:
			return fmt.Errorf("pin %q follows branch %q; only revision pins are supported", pin.Identity, *pin.State.Branch)
		case !gitRevisionPattern.MatchString(pin.State.Revision):
			return fmt.Errorf("pin %q has no exact revision", pin.Identity)
		}
	}
	return nil
}
