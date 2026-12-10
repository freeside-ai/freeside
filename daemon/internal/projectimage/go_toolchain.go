package projectimage

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/version"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	goToolchainVersion       = "1.27.5"
	goToolchainArchiveSHA256 = "6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb"
	goToolchainArchivePath   = "/opt/freeside/project-toolchain/go.tar.gz"

	golangciLintVersion       = "2.15.0"
	golangciLintArchiveSHA256 = "b4d8f17068b35ee6060cc2f69a16fb48740d706fbba81661c318649c114a6998"
	golangciLintArchivePath   = "/opt/freeside/project-toolchain/golangci-lint.tar.gz"

	goLauncherPath           = "/usr/local/bin/go"
	gofmtLauncherPath        = "/usr/local/bin/gofmt"
	golangciLintLauncherPath = "/usr/local/bin/golangci-lint"

	seedGoModPath = "/opt/freeside/project-seed/go.mod"
	seedGoSumPath = "/opt/freeside/project-seed/go.sum"

	goModuleProxyHost = "proxy.golang.org"
)

const (
	vacuumVersion       = "0.29.9"
	vacuumArchiveSHA256 = "058c377bb837faf24a940b41c15be8775f2c4770df910a71dc608fdd96c93c1b"
	vacuumArchivePath   = "/opt/freeside/project-toolchain/vacuum.tar.gz"

	shellcheckVersion       = "0.11.0"
	shellcheckArchiveSHA256 = "12b331c1d2db6b9eb13cfca64306b1b157a86eb69db83023e261eaa7e7c14588"
	shellcheckArchivePath   = "/opt/freeside/project-toolchain/shellcheck.tar.xz"

	pythonVersion       = "3.12.16+20261026"
	pythonArchiveSHA256 = "bb4b6392670c5d3f93876996fcaa19858a4a413a0c7720144c18b0d6f1f0db2d"
	pythonArchivePath   = "/opt/freeside/project-toolchain/python.tar.gz"

	procpsVersion         = "4.0.4-9"
	procpsSnapshot        = "20250730T150507Z"
	procpsArchiveSHA256   = "9afd4ad2e8da92322715114fb9555c63ce92f6c72bf72867e76ab2d6a7a3b541"
	procpsArchivePath     = "/opt/freeside/project-toolchain/procps.deb"
	libproc2ArchiveSHA256 = "e81069b58fe82223c71fcd74c760cb0fd3b0e61792fbaf2e5675fd948dc16dba"
	libproc2ArchivePath   = "/opt/freeside/project-toolchain/libproc2.deb"

	vacuumLauncherPath     = "/usr/local/bin/vacuum"
	shellcheckLauncherPath = "/usr/local/bin/shellcheck"
	pythonLauncherPath     = "/usr/bin/python3"
	psLauncherPath         = "/usr/bin/ps"
)

var goLauncherPaths = []string{
	goLauncherPath, gofmtLauncherPath, golangciLintLauncherPath,
	vacuumLauncherPath, shellcheckLauncherPath, pythonLauncherPath, psLauncherPath,
}

const (
	goMemoryDefaultsCall = "freeside_go_memory_defaults /sys/fs/cgroup/memory.max /sys/fs/cgroup/cpu.max"
	goMemoryDefaults     = `freeside_go_count() {
	case "$1" in
	'' | *[!0-9]*) return 1 ;;
	esac
}
freeside_go_memory_defaults() {
	go_memory_limit=
	go_cpu_quota=
	go_cpu_period=
	if [ -r "$1" ]; then
		read -r go_memory_limit <"$1" || :
	fi
	if ! freeside_go_count "$go_memory_limit"; then
		return 0
	fi
	go_memory_limit=$((go_memory_limit / 1048576))
	if [ "$go_memory_limit" -le 512 ]; then
		return 0
	fi
	go_memory_reserve=$((go_memory_limit / 4))
	if [ "$go_memory_reserve" -lt 512 ]; then
		go_memory_reserve=512
	fi
	go_memory_budget=$((go_memory_limit - go_memory_reserve))
	go_parallelism=$((go_memory_budget / 768))
	if [ "$go_parallelism" -lt 1 ]; then
		go_parallelism=1
	fi
	if [ -r "$2" ]; then
		read -r go_cpu_quota go_cpu_period <"$2" || :
	fi
	if freeside_go_count "$go_cpu_quota" && freeside_go_count "$go_cpu_period" &&
		[ "$go_cpu_period" -gt 0 ]; then
		go_cpu_limit=$(((go_cpu_quota + go_cpu_period - 1) / go_cpu_period))
		if [ "$go_cpu_limit" -ge 1 ] && [ "$go_parallelism" -gt "$go_cpu_limit" ]; then
			go_parallelism=$go_cpu_limit
		fi
	fi
	if [ -z "${GOMEMLIMIT:-}" ]; then
		export GOMEMLIMIT="$((go_memory_budget / go_parallelism))MiB"
	fi
	if [ -z "${GOFLAGS:-}" ]; then
		export GOFLAGS="-p=$go_parallelism"
	fi
}
`
)

const goToolchainLauncher = `#!/usr/bin/busybox sh
set -eu
case "${0##*/}" in
go | gofmt | golangci-lint) family=go ;;
vacuum) family=vacuum ;;
shellcheck) family=shellcheck ;;
python3) family=python ;;
ps) family=procps ;;
*)
	echo "unknown project Go launcher name: ${0##*/}" >&2
	exit 127
	;;
esac
` + goMemoryDefaults + `toolchain=/tmp/freeside-project-$family
complete() {
	case "$family" in
	go) [ -x "$toolchain/go/bin/go" ] && [ -x "$toolchain/go/bin/gofmt" ] && [ -x "$toolchain/golangci-lint/golangci-lint" ] ;;
	vacuum) [ -x "$toolchain/vacuum" ] ;;
	shellcheck) [ -x "$toolchain/shellcheck" ] ;;
	python) [ -x "$toolchain/bin/python3" ] ;;
	procps) [ -x "$toolchain/usr/bin/ps" ] && [ -f "$toolchain/usr/lib/aarch64-linux-gnu/libproc2.so.0" ] ;;
	esac
}
if ! complete; then
	staging=$(/usr/bin/busybox mktemp -d "/tmp/freeside-project-$family.XXXXXX")
	trap '/usr/bin/busybox rm -rf "$staging"' EXIT
	case "$family" in
	go)
		/usr/bin/busybox mkdir "$staging/golangci-lint"
		/usr/bin/busybox gzip -dc /opt/freeside/project-toolchain/go.tar.gz |
			/usr/bin/busybox tar -xf - -C "$staging"
		/usr/bin/busybox gzip -dc /opt/freeside/project-toolchain/golangci-lint.tar.gz |
			/usr/bin/busybox tar -xf - -C "$staging/golangci-lint" --strip-components=1
		;;
	vacuum)
		/usr/bin/busybox gzip -dc /opt/freeside/project-toolchain/vacuum.tar.gz |
			/usr/bin/busybox tar -xf - -C "$staging" vacuum
		;;
	shellcheck)
		/usr/bin/busybox xz -dc /opt/freeside/project-toolchain/shellcheck.tar.xz |
			/usr/bin/busybox tar -xf - -C "$staging" --strip-components=1
		;;
	python)
		/usr/bin/busybox gzip -dc /opt/freeside/project-toolchain/python.tar.gz |
			/usr/bin/busybox tar -xf - -C "$staging" --strip-components=1
		;;
	procps)
		/usr/bin/busybox dpkg-deb -x /opt/freeside/project-toolchain/procps.deb "$staging"
		/usr/bin/busybox dpkg-deb -x /opt/freeside/project-toolchain/libproc2.deb "$staging"
		;;
	esac
	/usr/bin/busybox mv -T "$staging" "$toolchain" 2>/dev/null ||
		/usr/bin/busybox rm -rf "$staging"
	trap - EXIT
	if ! complete; then
		echo "project $family root is incomplete" >&2
		exit 126
	fi
fi
case "$family" in
go)
	export GOTOOLCHAIN=local GOPROXY=off GOWORK=off GOMODCACHE=/opt/freeside/go-mod-cache
	export GOCACHE="${GOCACHE:-${HOME:-/tmp}/.cache/go-build}"
	` + goMemoryDefaultsCall + `
	case "${0##*/}" in
	go) exec "$toolchain/go/bin/go" "$@" ;;
	gofmt) exec "$toolchain/go/bin/gofmt" "$@" ;;
	golangci-lint) exec "$toolchain/golangci-lint/golangci-lint" "$@" ;;
	esac
	;;
vacuum) exec "$toolchain/vacuum" "$@" ;;
shellcheck) exec "$toolchain/shellcheck" "$@" ;;
python) exec "$toolchain/bin/python3" "$@" ;;
procps)
	export LD_LIBRARY_PATH="$toolchain/usr/lib/aarch64-linux-gnu"
	exec "$toolchain/usr/bin/ps" "$@"
	;;
esac
`

func goPrepareScript(moduleDir string) string {
	return "#!/usr/bin/busybox sh\nset -eu\n" + goPrepareChecks(moduleDir) + `cd "$module_dir"
exec go mod download
`
}

func goPrepareChecks(moduleDir string) string {
	unsupported := goUnsupportedEntries(moduleDir)
	for index, entry := range unsupported {
		unsupported[index] = "'" + entry + "'"
	}
	return `module_dir='` + cmp.Or(moduleDir, ".") + `'
if ! /usr/bin/busybox cmp -s "$module_dir/go.mod" /opt/freeside/project-seed/go.mod ||
	! /usr/bin/busybox cmp -s "$module_dir/go.sum" /opt/freeside/project-seed/go.sum; then
	echo "project Go module manifests differ from the baked image inputs" >&2
	exit 42
fi
for entry in ` + strings.Join(unsupported, " ") + `; do
	if [ -e "$entry" ] || [ -L "$entry" ]; then
		echo "project contributes unsupported Go input $entry" >&2
		exit 42
	fi
done
`
}

func goMaskedProbe(moduleDir string) []string {
	if moduleDir == "" {
		return []string{"go", "mod", "download"}
	}
	return []string{"go", "-C", moduleDir, "mod", "download"}
}

func renderGoContainerfile(request Request, recipeDigest domain.Digest) string {
	return fmt.Sprintf(`# Generated runtime artifact for %s at %s.
# It deliberately contributes no ENV, WORKDIR, ENTRYPOINT, CMD, USER, or
# VOLUME: project images pass the same ward realized-shape gate as agent bases.
ARG BASE_IMAGE
ARG PROJECT_TOOLCHAIN_BASE_IMAGE=%s
`, request.Repository, request.CommitSHA, nodeToolchainBaseImage) +
		goToolchainArgs() + "\n" +
		goToolchainStage("project-toolchain") + `
FROM ${BASE_IMAGE}

ARG BASE_DIGEST
ARG PROJECT_REPOSITORY
ARG PROJECT_REPOSITORY_ID
ARG PROJECT_COMMIT
ARG PROJECT_RECIPE_DIGEST
` + goFinalArgs + "\n" +
		goToolchainInstall("project-toolchain", "toolchain-launcher") + "\n" +
		goSeedCopy +
		fmt.Sprintf("COPY recipe.json %s\nCOPY prepare %s\n\n", ward.ProjectRecipePath, PreparationPath) +
		goModuleWarm() + `
LABEL org.opencontainers.image.title="freeside-project-image" \
	ai.freeside.base.digest="${BASE_DIGEST}" \
` + goLabels() + projectLabels +
		"# Bound recipe digest: " + string(recipeDigest) + "\n"
}

func goToolchainArgs() string {
	return fmt.Sprintf(`ARG PROJECT_GO_VERSION=%s
ARG PROJECT_GO_SHA256=%s
ARG PROJECT_GOLANGCI_LINT_VERSION=%s
ARG PROJECT_GOLANGCI_LINT_SHA256=%s
ARG PROJECT_VACUUM_VERSION=%s
ARG PROJECT_VACUUM_SHA256=%s
ARG PROJECT_SHELLCHECK_VERSION=%s
ARG PROJECT_SHELLCHECK_SHA256=%s
ARG PROJECT_PYTHON_VERSION=%s
ARG PROJECT_PYTHON_SHA256=%s
ARG PROJECT_PROCPS_VERSION=%s
ARG PROJECT_PROCPS_SNAPSHOT=%s
ARG PROJECT_PROCPS_SHA256=%s
ARG PROJECT_LIBPROC2_SHA256=%s
`, goToolchainVersion, goToolchainArchiveSHA256,
		golangciLintVersion, golangciLintArchiveSHA256,
		vacuumVersion, vacuumArchiveSHA256, shellcheckVersion, shellcheckArchiveSHA256,
		pythonVersion, pythonArchiveSHA256,
		procpsVersion, procpsSnapshot, procpsArchiveSHA256, libproc2ArchiveSHA256)
}

func goToolchainStage(stage string) string {
	return `# Verification toolchains belong to the project image, not the provider base.
# This stage downloads and verifies every pinned archive independently and
# proves each runs. The final image carries those compressed bytes plus a
# fixed launcher, so host-side provenance can hash the runtime source instead
# of trusting an extracted tree.
FROM ${PROJECT_TOOLCHAIN_BASE_IMAGE} AS ` + stage + `

ARG PROJECT_GO_VERSION
ARG PROJECT_GO_SHA256
ARG PROJECT_GOLANGCI_LINT_VERSION
ARG PROJECT_GOLANGCI_LINT_SHA256
ARG PROJECT_VACUUM_VERSION
ARG PROJECT_VACUUM_SHA256
ARG PROJECT_SHELLCHECK_VERSION
ARG PROJECT_SHELLCHECK_SHA256
ARG PROJECT_PYTHON_VERSION
ARG PROJECT_PYTHON_SHA256
ARG PROJECT_PROCPS_VERSION
ARG PROJECT_PROCPS_SNAPSHOT
ARG PROJECT_PROCPS_SHA256
ARG PROJECT_LIBPROC2_SHA256

RUN set -eux; \
	apt-get update; \
	apt-get install -y --no-install-recommends ca-certificates curl xz-utils; \
	rm -rf /var/lib/apt/lists/*

RUN set -eux; \
	mkdir -p /opt/freeside/project-toolchain/go-root /opt/freeside/project-toolchain/golangci-lint-root; \
	curl -fsSLo /opt/freeside/project-toolchain/go.tar.gz \
		"https://go.dev/dl/go${PROJECT_GO_VERSION}.linux-arm64.tar.gz"; \
	echo "${PROJECT_GO_SHA256}  /opt/freeside/project-toolchain/go.tar.gz" | sha256sum -c -; \
	tar -xzf /opt/freeside/project-toolchain/go.tar.gz \
		-C /opt/freeside/project-toolchain/go-root --strip-components=1; \
	test "$(GOTOOLCHAIN=local /opt/freeside/project-toolchain/go-root/bin/go env GOVERSION)" = \
		"go${PROJECT_GO_VERSION}"; \
	curl -fsSLo /opt/freeside/project-toolchain/golangci-lint.tar.gz \
		"https://github.com/golangci/golangci-lint/releases/download/v${PROJECT_GOLANGCI_LINT_VERSION}/golangci-lint-${PROJECT_GOLANGCI_LINT_VERSION}-linux-arm64.tar.gz"; \
	echo "${PROJECT_GOLANGCI_LINT_SHA256}  /opt/freeside/project-toolchain/golangci-lint.tar.gz" | sha256sum -c -; \
	tar -xzf /opt/freeside/project-toolchain/golangci-lint.tar.gz \
		-C /opt/freeside/project-toolchain/golangci-lint-root --strip-components=1; \
	/opt/freeside/project-toolchain/golangci-lint-root/golangci-lint --version | \
		grep -F "version ${PROJECT_GOLANGCI_LINT_VERSION} "

# The tools the scripts and API checks run. The python-build-standalone asset
# is named by the full version, whose part after + is the release tag; ps
# runs against the Debian library it links, as the launcher runs it.
RUN set -eux; \
	cd /opt/freeside/project-toolchain; \
	mkdir vacuum-root shellcheck-root python-root procps-root; \
	curl -fsSLo vacuum.tar.gz \
		"https://github.com/daveshanley/vacuum/releases/download/v${PROJECT_VACUUM_VERSION}/vacuum_${PROJECT_VACUUM_VERSION}_linux_arm64.tar.gz"; \
	echo "${PROJECT_VACUUM_SHA256}  vacuum.tar.gz" | sha256sum -c -; \
	tar -xzf vacuum.tar.gz -C vacuum-root vacuum; \
	test "$(vacuum-root/vacuum version)" = "${PROJECT_VACUUM_VERSION}"; \
	curl -fsSLo shellcheck.tar.xz \
		"https://github.com/koalaman/shellcheck/releases/download/v${PROJECT_SHELLCHECK_VERSION}/shellcheck-v${PROJECT_SHELLCHECK_VERSION}.linux.aarch64.tar.xz"; \
	echo "${PROJECT_SHELLCHECK_SHA256}  shellcheck.tar.xz" | sha256sum -c -; \
	tar -xJf shellcheck.tar.xz -C shellcheck-root --strip-components=1; \
	shellcheck-root/shellcheck --version | grep -Fx "version: ${PROJECT_SHELLCHECK_VERSION}"; \
	curl -fsSLo python.tar.gz \
		"https://github.com/astral-sh/python-build-standalone/releases/download/${PROJECT_PYTHON_VERSION#*+}/cpython-${PROJECT_PYTHON_VERSION}-aarch64-unknown-linux-gnu-install_only_stripped.tar.gz"; \
	echo "${PROJECT_PYTHON_SHA256}  python.tar.gz" | sha256sum -c -; \
	tar -xzf python.tar.gz -C python-root --strip-components=1; \
	test "$(python-root/bin/python3 --version)" = "Python ${PROJECT_PYTHON_VERSION%+*}"; \
	curl -fsSLo procps.deb \
		"https://snapshot.debian.org/archive/debian/${PROJECT_PROCPS_SNAPSHOT}/pool/main/p/procps/procps_${PROJECT_PROCPS_VERSION}_arm64.deb"; \
	echo "${PROJECT_PROCPS_SHA256}  procps.deb" | sha256sum -c -; \
	curl -fsSLo libproc2.deb \
		"https://snapshot.debian.org/archive/debian/${PROJECT_PROCPS_SNAPSHOT}/pool/main/p/procps/libproc2-0_${PROJECT_PROCPS_VERSION}_arm64.deb"; \
	echo "${PROJECT_LIBPROC2_SHA256}  libproc2.deb" | sha256sum -c -; \
	dpkg-deb -x procps.deb procps-root; \
	dpkg-deb -x libproc2.deb procps-root; \
	test "$(LD_LIBRARY_PATH=procps-root/usr/lib/aarch64-linux-gnu procps-root/usr/bin/ps --version)" = \
		"ps from procps-ng ${PROJECT_PROCPS_VERSION%-*}"
`
}

const goFinalArgs = `ARG PROJECT_GO_VERSION
ARG PROJECT_GO_SHA256
ARG PROJECT_GOLANGCI_LINT_VERSION
ARG PROJECT_GOLANGCI_LINT_SHA256
ARG PROJECT_VACUUM_VERSION
ARG PROJECT_VACUUM_SHA256
ARG PROJECT_SHELLCHECK_VERSION
ARG PROJECT_SHELLCHECK_SHA256
ARG PROJECT_PYTHON_VERSION
ARG PROJECT_PYTHON_SHA256
ARG PROJECT_PROCPS_VERSION
ARG PROJECT_PROCPS_SHA256
ARG PROJECT_LIBPROC2_SHA256
`

func goToolchainInstall(stage, launcher string) string {
	var copies strings.Builder
	for _, path := range []string{
		goToolchainArchivePath, golangciLintArchivePath,
		vacuumArchivePath, shellcheckArchivePath, pythonArchivePath,
		procpsArchivePath, libproc2ArchivePath,
	} {
		copies.WriteString("COPY --from=" + stage + " " + path + " " + path + "\n")
	}
	var launcherCopies strings.Builder
	for _, path := range goLauncherPaths {
		launcherCopies.WriteString("COPY " + launcher + " " + path + "\n")
	}
	return copies.String() + `# Clear the launcher paths with the base's own already-trusted static BusyBox
# before each COPY, so COPY lands a fresh regular file and never writes
# through a symlink an approved base may carry there (the Node path's #518).
RUN ["/usr/bin/busybox", "rm", "-f", "` + strings.Join(goLauncherPaths, `", "`) + `"]
` + launcherCopies.String() + `
RUN set -eux; \
	test "$(go env GOVERSION)" = "go${PROJECT_GO_VERSION}"; \
	test "$(go env GOTOOLCHAIN GOPROXY GOWORK GOMODCACHE)" = "$(printf '%s\n' local off off ` + GoModuleCachePath + `)"; \
	golangci-lint --version | grep -F "version ${PROJECT_GOLANGCI_LINT_VERSION} "; \
	test "$(vacuum version)" = "${PROJECT_VACUUM_VERSION}"; \
	shellcheck --version | grep -Fx "version: ${PROJECT_SHELLCHECK_VERSION}"; \
	test "$(python3 --version)" = "Python ${PROJECT_PYTHON_VERSION%+*}"; \
	test "$(ps --version)" = "ps from procps-ng ${PROJECT_PROCPS_VERSION%-*}"; \
	mkdir -p ` + GoModuleCachePath + ` /opt/freeside/project-seed; \
	rm -rf /tmp/freeside-project-*
`
}

const goSeedCopy = "COPY go.mod go.sum /opt/freeside/project-seed/\n"

func goModuleWarm() string {
	return `# Cache warming builds and runs nothing from the repository: it downloads the
# module closure go.mod and go.sum pin into the module cache, verifying every
# module against go.sum, and anything go.sum lacks against the checksum
# database. The launcher pins GOPROXY=off for every later process, so this one
# step runs the same verified archive directly. It fetches from one proxy with
# no direct fallback, so no module comes from its own VCS host: GOENV=off
# drops any go env file the base carries, which an empty variable would not
# override, and the private and insecure lists are cleared. The fresh
# verification workspace hydrates offline from this cache through the
# image-owned preparation helper.
RUN set -eux; \
	warm=$(mktemp -d /tmp/freeside-go-warm.XXXXXX); \
	tar -xzf ` + goToolchainArchivePath + ` -C "$warm"; \
	cd /opt/freeside/project-seed; \
	env GOENV=off GOTOOLCHAIN=local GOWORK=off GOFLAGS= GOPROXY=https://` + goModuleProxyHost + ` \
		GONOPROXY= GOPRIVATE= GOINSECURE= GONOSUMDB= GOSUMDB=sum.golang.org \
		GOMODCACHE=` + GoModuleCachePath + ` GOCACHE="$warm/cache" \
		"$warm/go/bin/go" mod download; \
	rm -rf "$warm"
`
}

func goLabels() string {
	return `	ai.freeside.project.toolchain.go.version="${PROJECT_GO_VERSION}" \
	ai.freeside.project.toolchain.go.archive-sha256="${PROJECT_GO_SHA256}" \
	ai.freeside.project.toolchain.golangci-lint.version="${PROJECT_GOLANGCI_LINT_VERSION}" \
	ai.freeside.project.toolchain.golangci-lint.archive-sha256="${PROJECT_GOLANGCI_LINT_SHA256}" \
	ai.freeside.project.toolchain.vacuum.version="${PROJECT_VACUUM_VERSION}" \
	ai.freeside.project.toolchain.vacuum.archive-sha256="${PROJECT_VACUUM_SHA256}" \
	ai.freeside.project.toolchain.shellcheck.version="${PROJECT_SHELLCHECK_VERSION}" \
	ai.freeside.project.toolchain.shellcheck.archive-sha256="${PROJECT_SHELLCHECK_SHA256}" \
	ai.freeside.project.toolchain.python.version="${PROJECT_PYTHON_VERSION}" \
	ai.freeside.project.toolchain.python.archive-sha256="${PROJECT_PYTHON_SHA256}" \
	ai.freeside.project.toolchain.procps.version="${PROJECT_PROCPS_VERSION}" \
	ai.freeside.project.toolchain.procps.archive-sha256="${PROJECT_PROCPS_SHA256}" \
	ai.freeside.project.toolchain.libproc2.version="${PROJECT_PROCPS_VERSION}" \
	ai.freeside.project.toolchain.libproc2.archive-sha256="${PROJECT_LIBPROC2_SHA256}" \
`
}

func stageGoInputs(contextDir, sourceDir, moduleDir string) error {
	module := sourceDir
	if moduleDir != "" {
		for _, segment := range strings.Split(moduleDir, "/") {
			module = filepath.Join(module, segment)
			info, err := os.Lstat(module)
			if errors.Is(err, os.ErrNotExist) || (err == nil && !info.IsDir()) {
				return fmt.Errorf("go module directory %s is not a directory at the commit", moduleDir)
			} else if err != nil {
				return fmt.Errorf("inspect go module directory %s: %w", moduleDir, err)
			}
		}
	}
	for _, name := range goUnsupportedEntries(moduleDir) {
		present, err := entryExists(filepath.Join(sourceDir, filepath.FromSlash(name)))
		if err != nil {
			return fmt.Errorf("inspect unsupported Go input %s: %w", name, err)
		}
		if present {
			return fmt.Errorf("source contains unsupported Go input %s", name)
		}
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		if err := copyRegularFile(
			filepath.Join(module, name), filepath.Join(contextDir, name), maxManifestBytes,
		); err != nil {
			return fmt.Errorf("copy %s from exact commit: %w", path.Join(moduleDir, name), err)
		}
	}
	goMod, err := os.ReadFile(filepath.Join(contextDir, "go.mod")) //nolint:gosec // G304: fixed manifest name inside the private build context
	if err != nil {
		return fmt.Errorf("read baked go.mod: %w", err)
	}
	if err := checkGoModule(goMod); err != nil {
		return fmt.Errorf("%s: %w", path.Join(moduleDir, "go.mod"), err)
	}
	return nil
}

func goUnsupportedEntries(moduleDir string) []string {
	entries := []string{path.Join(moduleDir, "vendor")}
	for dir := moduleDir; ; dir = path.Dir(dir) {
		if dir == "." {
			dir = ""
		}
		entries = append(entries, path.Join(dir, "go.work"))
		if dir == "" {
			return entries
		}
	}
}

func goLocalReplaceInput(moduleDir string) string {
	return path.Join(moduleDir, "go.mod") + " replace with a local path"
}

func goModHasLocalReplace(goMod []byte) bool {
	directives, err := goModDirectives(goMod)
	if err != nil {
		return false
	}
	for _, directive := range directives {
		if directive.verb != "replace" {
			continue
		}
		for index, arg := range directive.args {
			if arg == "=>" && index+1 < len(directive.args) &&
				goReplacementIsLocalPath(directive.args[index+1]) {
				return true
			}
		}
	}
	return false
}

func checkGoModule(goMod []byte) error {
	directives, err := goModDirectives(goMod)
	if err != nil {
		return err
	}
	for _, directive := range directives {
		switch directive.verb {
		case "go":
			if len(directive.args) != 1 || !version.IsValid("go"+directive.args[0]) {
				return fmt.Errorf("go.mod line %d: malformed go directive", directive.line)
			}
			if version.Compare("go"+directive.args[0], "go"+goToolchainVersion) > 0 {
				return fmt.Errorf("go.mod requires go %s, above the baked Go %s",
					directive.args[0], goToolchainVersion)
			}
		case "toolchain":
			if len(directive.args) != 1 || directive.args[0] != "go"+goToolchainVersion {
				return fmt.Errorf("go.mod line %d: toolchain directive %q names a toolchain other than the baked go%s",
					directive.line, strings.Join(directive.args, " "), goToolchainVersion)
			}
		case "replace":
			arrow := -1
			for index, arg := range directive.args {
				if arg == "=>" {
					arrow = index
				}
			}
			if arrow < 0 || arrow == len(directive.args)-1 {
				return fmt.Errorf("go.mod line %d: malformed replace directive", directive.line)
			}
			if target := directive.args[arrow+1]; goReplacementIsLocalPath(target) {
				return fmt.Errorf("go.mod line %d: replace target %q is a local path, which no project image serves",
					directive.line, target)
			}
		}
	}
	return nil
}

func goReplacementIsLocalPath(target string) bool {
	return strings.HasPrefix(target, "/") || strings.HasPrefix(target, "./") ||
		strings.HasPrefix(target, "../") || target == "." || target == ".."
}

type goModDirective struct {
	line int
	verb string
	args []string
}

func goModDirectives(goMod []byte) ([]goModDirective, error) {
	var (
		directives []goModDirective
		block      string
	)
	scanner := bufio.NewScanner(bytes.NewReader(goMod))
	scanner.Buffer(make([]byte, 0, 64<<10), maxManifestBytes)
	for line := 1; scanner.Scan(); line++ {
		fields, err := goModFields(scanner.Text())
		if err != nil {
			return nil, fmt.Errorf("go.mod line %d: %w", line, err)
		}
		switch {
		case len(fields) == 0:
		case block != "" && len(fields) == 1 && fields[0] == ")":
			block = ""
		case block != "":
			directives = append(directives, goModDirective{line: line, verb: block, args: fields})
		case len(fields) == 2 && fields[1] == "(":
			block = fields[0]
		default:
			directives = append(directives, goModDirective{line: line, verb: fields[0], args: fields[1:]})
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read go.mod: %w", err)
	}
	if block != "" {
		return nil, fmt.Errorf("go.mod: unterminated %s block", block)
	}
	return directives, nil
}

func goModFields(line string) ([]string, error) {
	var fields []string
	for {
		line = strings.TrimLeft(line, " \t\r")
		switch {
		case line == "" || strings.HasPrefix(line, "//"):
			return fields, nil
		case line[0] == '(' || line[0] == ')':
			fields = append(fields, line[:1])
			line = line[1:]
		case line[0] == '"' || line[0] == '`':
			quoted, err := strconv.QuotedPrefix(line)
			if err != nil {
				return nil, fmt.Errorf("malformed quoted string")
			}
			value, err := strconv.Unquote(quoted)
			if err != nil {
				return nil, fmt.Errorf("malformed quoted string")
			}
			fields = append(fields, value)
			line = line[len(quoted):]
		default:
			end := strings.IndexAny(line, " \t\r()")
			if comment := strings.Index(line, "//"); comment >= 0 && (end < 0 || comment < end) {
				end = comment
			}
			if end < 0 {
				end = len(line)
			}
			fields = append(fields, line[:end])
			line = line[end:]
		}
	}
}
