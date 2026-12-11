# Match Execution Hosts on Launcher Build

Chose to stamp a second build identity, `launcher_build` (`-X main.launcherBuild=<hash>`), into `freesided` and match each execution host's launcher against the daemon on `launcher_build`, over matching on `daemon_build` (`main.version`) or tolerating two-version protocol skew. Planned in #4614; revises plan revision 137 (`docs/plan.md` §5.7 Execution Hosts and §10; plan revision 159).

Under revision 137 and `devlog/2026-12-10-0921-daemon-build-name.md`, `cordonhost` compared `main.version`, which is the last commit that changed `daemon/`. Every merge under `daemon/`, including engine, store, UI-API, and test-only changes, invalidated every enrolled execution host as `other_build` until the fleet rebuilt and updated it.

## Closure Over `internal/cordonhost` and `internal/commitplancheck`

`launcher_build` is a deterministic SHA-256 digest computed by `daemon/cmd/freeside-launcher-build` over the union of the Go import closures of `daemon/internal/cordonhost` and `daemon/internal/commitplancheck`. Every cordoned launch's tools directory receives a `freeside-commit-plan` shim (`internal/cordon/launch.go`) that runs `<launcher's freesided> commit-plan`, which `daemon/cmd/freesided/commit_plan.go` dispatches to `internal/commitplancheck`. Including both roots ensures changes to the commit-plan checker invalidate hosts too. To make the launcher closure complete with no hand-kept file list, this work unit moved:

- the cordon configuration builder (`BackendConfig`, defaults, `Account`, `LookupAccount`, `DaemonDir`, `NewConfig`, and `BackendFlags`) from `daemon/internal/daemoncompose/cordon_backend.go` and `daemon/cmd/freesided/cordon.go` into `daemon/internal/cordon/host_config.go`; and
- every launcher verb (`probe`, `stand-in`, `disclaim`, `supervise`, `serve`, and `holds`) from `daemon/cmd/freesided/cordon.go` into `daemon/internal/cordonhost/launcher.go` behind `cordonhost.Main`.

Only the `cordonhost.Main` and `commitplancheck.Run` dispatch lines remain in `daemon/cmd/freesided`. Before those moves, `cmd/freesided/cordon.go` imported `daemoncompose`, whose 56-package closure changed in almost every daemon merge.

## Hash Inputs and Toolchain Handling

`daemon/cmd/freeside-launcher-build` runs `go list -deps -json ./internal/cordonhost ./internal/commitplancheck` with `GOFLAGS=` and `GOWORK=off`, fails loudly on any package error or incomplete listing, and hashes one canonical stream:

1. the stream version tag `freeside.launcher-build/v1`;
2. every in-module package in the closure, sorted by import path, and every non-`_test.go` source, native (`CFiles`, `CXXFiles`, `MFiles`, `HFiles`, `FFiles`, `SFiles`, `SwigFiles`, `SwigCXXFiles`, `SysoFiles`, `IgnoredOtherFiles`), and embedded file across build tags, sorted by module-relative path with path, byte length, and raw bytes;
3. every external module in the closure as `path@version` (plus its `replace` target when set), sorted and deduplicated; and
4. `go.mod`'s `go` and `toolchain` lines.

Including Objective-C `MFiles` and `IgnoredOtherFiles` ensures cgo files such as `internal/cordon`'s `reach_darwin_cgo.m` and `standin_darwin_cgo.m` enter the hash on every platform and build-tag setting.

The Go toolchain enters only through `go.mod`'s `go` and `toolchain` directives, not by hashing the local Go binary's version. This matches `daemon_build` today and keeps the hash a pure function of the source tree, at the accepted cost that a launcher built by a newer local Go than `go.mod` names gets the same hash.

## Expected Gain Versus Revision 116

Of the 200 most recent first-parent merges before `6840670`, 114 changed non-test, non-Markdown `daemon/` code, and 62 of those touched the 22-package `cordonhost` closure (led by `internal/domain`, `internal/cordon`, and `internal/ward`). Including `internal/commitplancheck` adds one package to the closure, so the ~46% measurement is unchanged in substance. Roughly 46% of daemon-code merges therefore leave hosts eligible, plus every test-only or Markdown-only merge under `daemon/`. That is lower than the 71% figure in revision 116's study (`devlog/2026-11-11-1630-graceful-updates-and-version-skew.md`), which measured a narrower runner-side set that excluded `internal/domain`. Splitting `internal/domain` or `internal/ward` out of `cordonhost`'s imports is left out of scope here.

## Hello Wire Key Rename

Renamed the hello JSON key from `build` to `launcher_build` (and the Go fields from `Build` to `LauncherBuild`, keeping `BuildMismatchError` and its fields). A mixed old/new daemon and launcher therefore cannot compare a daemon commit name against a launcher closure hash: each sees an empty build from the peer, refuses with `ErrBuildMismatch` before any token or request crosses, and displays "hasn't said which" until updated. Unstamped binaries (such as local test runs or `scripts/exit-root.sh`) fall back to `daemon_build`. `daemon_build` keeps all its other uses, including update drains, preflight, prelaunch, and lineup records.

## Refute-First Pass

One fresh-context reviewer tried to prove the change wrong before push.

- **Confirmed and fixed:** the host runs `freesided commit-plan` through the shim, outside `cordonhost`'s closure, so the hash now covers `internal/commitplancheck` too. The installer's build lacked the hash's `GOWORK=off`, so a `go.work` could change the launcher without changing its hash; the build now sets it. `app/README.md` and plan §5.7's eligibility list still named the daemon's build; both now name the launcher build.
- **Disproved by checks:** an old launcher paired with a new daemon, or the reverse, can't connect: the missing key decodes empty, differs from the peer's build, and refuses with `ErrBuildMismatch` before any configuration check. The hash came out the same for darwin and linux on arm64 and amd64 and with `CGO_ENABLED=0`. No package outside the hashed closure has an `init` or assigns a closure package's globals. The moved files match their sources apart from naming and the build parameter.
- **Allowed by decision:** the local Go toolchain isn't hashed (Hash Inputs above). Two unstamped builds can share `(devel)` as their launcher build; the installer always stamps, so production can't reach it.

## Accepted Costs and Follow-Up

- **Code outside the closure still links into `freesided`.** Because the launcher is the `freesided` binary, `init` functions of unrelated packages and `cmd/freesided`'s dispatch lines run outside the hashed closure; putting launcher logic back in `cmd/freesided` or `daemoncompose` would escape the hash.
- **Fleet must pass `-X main.launcherBuild`.** The installer now stamps `-X main.launcherBuild=$launcher_build` beside `-X main.version=$daemon_build` and records `FreesideLauncherBuild` in `Info.plist`. Once this merges and `prod` is reinstalled, the fleet repository's launcher build must also pass `-X main.launcherBuild` from `prod`'s `FreesideLauncherBuild`, or its SHA-256 check against `FreesideDaemonDigest` refuses every launcher install. Follow-up: `bennelsonweiss/fleet#129`.

Revisit when churn in `internal/domain` invalidates execution hosts often enough to justify splitting a smaller launcher-facing domain package, or when the launcher becomes its own binary separate from `freesided`.
