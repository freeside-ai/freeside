#!/usr/bin/env bash
# check.sh — the single entry point for a component's standard checks.
#
# Usage: check.sh <component> [step...]
#        check.sh daemon test -- <go test argument>...
#        check.sh scripts [step...] -- <suite>...
#        check.sh --list
#
# Runs the named steps for one component, in the order given, or every
# step for that component when none is named. CI runs the same steps
# through this script, so the step list here is the authoritative
# definition of "the standard lint, build, and test checks" for a
# component; the per-component README documents operator tools that
# are not checks (installers, live runs).
#
# Components and steps (`--list` prints the same table):
#   daemon       build test vet lint
#   app          generate format test linux build-mac build-ios comment-tools ephemeral
#   api          lint digest policy compat
#   scripts      syntax shellcheck suites vocabulary tier-a-paths skill-mirrors credential-literals recipe-selectors test-guards trackercollect
#   convergence  run
#   docs         plan-links
#
# Pinned tools: `scripts shellcheck` needs shellcheck, `daemon lint` needs
# golangci-lint, and `api lint` and `api policy` need vacuum. mise.toml pins
# each one's release and mise.lock its checksums. Before any step runs,
# check.sh takes the PATH binary when it reports the pinned version. Otherwise
# it has mise install the pinned release under the lockfile and takes that
# binary by its absolute path. golangci-lint must also be built with a Go whose
# major.minor is at least daemon/go.mod's `go` line. When neither binary
# serves, check.sh exits 1 and says why. PATH comes first so that a machine
# holding the pinned releases needs neither mise nor a network.
# CI (.github/workflows/) installs its own copies; scripts/test-check.sh fails
# when its pins differ from mise.toml's.
#
# Tool overrides, for CI runners that install pinned binaries and for
# local machines with a tool outside PATH. The three pinned tools' overrides
# run as given, unchecked, from inside the checkout:
#   GOLANGCI_LINT  command for golangci-lint
#   SHELLCHECK     command for shellcheck
#   VACUUM         command for vacuum
#   OASDIFF        command for the breaking-change differ the `api compat`
#                  step runs (default: `go run` of the oasdiff module that
#                  scripts/api-compatibility-check.sh pins; CI installs a
#                  checksum-verified binary). The step also needs jq and
#                  origin/main.
#
# macOS verification executor:
#   APP_MACVERIFY  non-empty runs `app test`, `app build-mac`, and
#                  `app build-ios` the way a slot of the macOS verification
#                  executor needs (daemon/README.md, Install the macOS
#                  Verification Executor), and `app generate` and
#                  `app linux` the way a cordoned check needs: SwiftPM's
#                  `swift test` and `swift package` gain --disable-sandbox,
#                  since SwiftPM's sandbox-exec can't nest inside the room's
#                  or the cordon's sandbox (generate-api-client.sh reads the
#                  switch itself), and xcodebuild reads the job's seeded
#                  ../source-packages through git, writes ../derived-data,
#                  and runs with SwiftPM's and Xcode's sandboxes off, since
#                  neither nests inside the room's. `app comment-tools`
#                  and `app ephemeral` drop SwiftPM's sandbox under it
#                  too, and a cordoned writer sets it (app/README.md,
#                  Building as a Cordoned Writer). Unset or empty, the
#                  steps run exactly as CI runs them. The trusted recipe
#                  sets it because it can't name a `..` path itself
#                  (devlog/2026-11-10-1040-app-steps-executor-switch.md).
#                  `convergence run` passes it on: run-convergence.sh adds
#                  --disable-sandbox to its swift commands, and in a slot
#                  it also binds the harness to the slot's reserved ports
#                  (FREESIDE_VERIFY_PORTS, which the room sets).
#
# Swift build products:
#   The app, convergence, and ephemeral steps build in app/.build, and
#   `app comment-tools` in app/CommentTools/.build. In a cordoned run's
#   worktree they build in the run's own tmp instead, whatever the
#   environment, because the import limit counts ignored files
#   (app/scripts/swift-scratch.sh). When APP_MACVERIFY is unset or empty,
#   `app build-mac` and `app build-ios` write Xcode derived data under
#   app/DerivedData/check in an ordinary checkout, or in the run's own
#   tmp (`swift-xcode-derived-data`) in a cordoned run's worktree.
#
# Daemon Go flags:
#   Every daemon step appends -trimpath to GOFLAGS: unset becomes
#   -trimpath, and GOFLAGS=-p=2 becomes "-p=2 -trimpath". Without it Go
#   hashes each package's absolute directory into its cache keys, so
#   checkouts at different paths share none of the daemon module's
#   compiled packages or test results. The environment variable shadows a
#   GOFLAGS set only with `go env -w`, so pass extra flags in the
#   environment. A bare `go test` without the flag shares no daemon
#   package entries with these steps. Under -trimpath, runtime.Caller
#   returns import paths, not file paths, so tests find repository files
#   from the working directory, which go test sets to the package
#   directory.
#   -trimpath has one gap: for a file that imports "C", Go caches generated
#   source that names the file by the absolute path of the checkout that
#   compiled it (golang.org/issue/36072), and leaves that path out of the
#   cache key. vet and lint open the path, so they would read another
#   checkout's file, or fail once that checkout is gone. These two steps
#   therefore append to CGO_CPPFLAGS a macro that names this checkout. Go
#   hashes the variable into the keys of packages with cgo files only, so
#   those get an entry per checkout and the rest stay shared. build and test
#   get CGO_CPPFLAGS as the caller left it. As with GOFLAGS, the variable
#   shadows a CGO_CPPFLAGS set only with `go env -w`.
#
# Daemon build targets:
#   DAEMON_BUILD_NATIVE_ONLY  non-empty limits `daemon build` to
#                          `go build ./...` for this host and skips the
#                          linux/arm64 cross-compiles of freeside-export and
#                          freeside-commit-plan. CI sets it on the macOS
#                          pull request jobs, because the Linux build job
#                          compiles both on every daemon pull request. Unset
#                          or empty, all three builds run.
#
# Go build cache cap:
#   FREESIDE_GOCACHE_LIMIT_GB  cap on the Go build cache in whole gigabytes
#                              of 10^9 bytes (default: 40, or 0 when CI is
#                              non-empty); 0 turns the trim off
# Go deletes cache entries only after 5 unused days and has no size limit,
# so once per `check.sh daemon` invocation, before the first step, the cache
# `go env GOCACHE` names is trimmed by scripts/go-cache-trim.py. It walks the
# cache at most once an hour (state in
# ${XDG_CACHE_HOME:-$HOME/.cache}/freeside/go-cache-trim), and over the cap
# deletes least recently used entries until the cache is at or under 75% of
# it. It keeps every entry modified in the last 2 hours, which covers every
# entry used in the last hour (Go refreshes an entry's modification time only
# once it is an hour old); when only those remain, it warns. It skips an
# entry it can't delete. A missing python3, no cache directory, or a failed
# trim prints a notice and the steps run anyway. A bare `go test` gets no
# cap.
#
# Local daemon lint runs:
#   GOLANGCI_LINT_CACHE  defaults to
#     ${XDG_CACHE_HOME:-$HOME/.cache}/freeside/golangci-lint<absolute checkout root>
# Separate checkout caches prevent golangci-lint from reporting cached paths
# from sibling worktrees. Explicit values pass through unchanged, including
# an empty value (the linter's native default); shared or empty overrides give
# up automatic isolation. The linter reads cgo files through the Go build
# cache, which this doesn't isolate; CGO_CPPFLAGS does (Daemon Go flags).
# CI lint runs separately through golangci-lint-action.
#
# Local daemon test runs:
#   DAEMON_TEST_MAX_RUNS   simultaneous test steps (default: 1, or 0 when
#                          CI is non-empty); 0 turns the limit off
#   DAEMON_TEST_STATE_DIR  shared per-user state directory (default:
#                          ${XDG_CACHE_HOME:-$HOME/.cache}/freeside/daemon-test)
#   DAEMON_TEST_INTEGRATION_PARTITIONS
#                          concurrent -run partitions of internal/integration
#                          in a full run (default: 3, CI's shard count); 1
#                          runs go test ./... whole with no discovery pass
#   DAEMON_TEST_HEARTBEAT_SECONDS
#                          interval of the `daemon test: still running` line
#                          a local run prints to stderr while its tests run
#                          (default: 60), so a supervisor's silence limit
#                          never ends a long package; shard runs print none
# A full run with more than one partition needs python3: it lists the
# packages and compiles the integration families (daemon-test-shards.py
# local), then starts one go test of every other package beside one go test
# per partition, all inside the one slot, and prints each partition's output
# whole after the run. A failed discovery fails the step with Go's build
# output; it never falls back to a partial run. Shard runs and `--` runs
# ignore the setting. A run holding a slot under a limit above 1 runs whole
# unless the setting is present, since each partition would take the slot's
# whole GOMAXPROCS share.
# A queued run names the limit, state directory, and holders every 30 seconds.
# The local (non-shard) path passes -timeout 30m before the package
# arguments, so a -timeout after `--` wins. While it holds a slot, the test
# child gets TMPDIR=<slot>.tmp.noindex and HOME=<slot>.home.noindex, each
# emptied at the start and removed at exit; Spotlight skips a directory named
# *.noindex. The throwaway HOME means a test that removes os.UserHomeDir()
# removes only that. So that Go keeps its caches, settings, and downloads,
# the child also gets GOCACHE, GOMODCACHE, GOPATH, and GOENV as `go env`
# reports them under the caller's HOME; a failed `go env` fails the step. So
# that a mise shim on PATH still finds its installs and global tool versions,
# it also gets MISE_DATA_DIR and MISE_CONFIG_DIR: the caller's own values, or
# else ${XDG_DATA_HOME:-$HOME/.local/share}/mise and
# ${XDG_CONFIG_HOME:-$HOME/.config}/mise under the caller's HOME. A
# run whose environment sets an opt-in live-suite variable (a name that
# starts with FREESIDE_ and contains _LIVE) keeps the inherited HOME and
# says so, since live suites drive tools against the real home. Under a
# limit above 1 the child also gets GOMAXPROCS of cores / limit rounded up,
# minimum 2, unless GOMAXPROCS is already set. A run without a slot keeps
# TMPDIR, HOME, and GOMAXPROCS as inherited.
# On macOS a slot-holding run with the slot HOME also starts each go test
# under `sandbox-exec -f scripts/daemon-test.sb`, which denies file writes
# under /Users, /Volumes, /Applications, and the caller's HOME, then allows
# them under GOCACHE, GOMODCACHE, and the slot's .home.noindex, .tmp.noindex,
# and .decoy directories, so a test can't write or delete the real home by
# any path it computes. The paths pass as -D parameters with symbolic links
# resolved, since the sandbox matches resolved paths. The partition discovery
# pass, which runs no test, stays outside it. DAEMON_TEST_SANDBOX=0 turns it
# off for a run that must write into the checkout, such as a golden -update
# run; any value but 0 or 1 is a usage error. check.sh first applies the
# profile to /usr/bin/true: a failure with `sandbox_apply: Operation not
# permitted` means an enclosing sandbox, which refuses a nested one and
# already limits the tests, so the run goes on without check.sh's own; any
# other failure fails the step. Each case that turns it off prints a notice.
# A run without a slot or with a live-suite variable, a shard run, and a
# Linux run get no sandbox.
# Outside CI on macOS, when git resolves to /usr/bin/git, the test step uses
# xcrun's git through a stable directory containing only git on PATH, with
# its helpers and config preserved. Other git installations and later steps
# are unchanged.
# The test step clears every repository variable git names (rev-parse
# --local-env-vars), then runs the tests with GIT_DIR naming the linked
# worktree of a decoy repository, as `git rebase -x` does from a worktree. It
# fails, printing the difference, when the decoy's .git changed, even if every
# test passed: a fixture git helper that inherits GIT_* instead of starting
# from gitenv.Scrubbed() wrote to it. The decoy sits beside the held slot so
# GIT_DIR stays stable for Go's test cache; without a slot it is a fresh
# temporary directory. The shard runner passes the environment through to go
# test unchanged; a change that sanitizes it would disarm this guard. A test
# result cached by any earlier run, decoy or not, does not rerun, and opt-in
# live suites skip, so only an uncached run (CI's shards) covers every default
# test. The earlier run can be in another checkout of the same source, so a
# new checkout no longer guarantees a first real run. Go rechecks files a
# test read inside daemon/ by their absolute path, so those tests rerun per
# checkout, but it never rechecks files outside daemon/: a test that reads
# api/openapi.yaml or prompts/ can replay a pass recorded before that file
# changed.
# CI shard runs require all of DAEMON_TEST_SHARD_KIND (rest, freesided,
# store, engine, publish, daemoncompose, signet-cordon, integration, or
# darwin), DAEMON_TEST_SHARD_INDEX, DAEMON_TEST_SHARD_COUNT,
# DAEMON_TEST_INTEGRATION_SHARDS, and DAEMON_TEST_EVIDENCE_DIR. Indices are
# one-based; the rest, signet-cordon, and darwin shards use 1/1.
# Shards disable test-result caching and retain full execution evidence.
# Arguments after `daemon test --` replace ./... as the go test arguments,
# run from daemon/, under the same slot, git shim, and decoy as a full run;
# name at least one package. Shard runs refuse them, and the PASS line names
# them so a narrow run never reads as a full one.
#
# Scripts suites:
#   Every scripts/test-*.sh is a hermetic regression suite (synthetic repos
#   and command stand-ins, no network); a new suite joins by name. The
#   `suites` step runs each one in name order.
#   SCRIPTS_SUITE_SHARD  i/n runs only shard i of n (one-based, no leading
#                        zeros, i <= n <= 999), as CI's scripts matrix does;
#                        unset runs every suite. A malformed value is a
#                        usage error, checked only when `suites` is among
#                        the steps. The shards partition the discovered
#                        suites: longest first by the measured seconds this
#                        file fixes in SCRIPTS_SUITE_SECONDS (any other
#                        suite weighs 1), then by name, each to the shard
#                        with the least total weight so far, ties to the
#                        lowest shard. A split suite's seconds count four
#                        times, because it fills all four lanes of a CI
#                        runner. So do SCRIPTS_FIRST_SHARD_LINT_SECONDS,
#                        which shard 1 starts from because its CI job also
#                        runs shellcheck.
#                        Every suite lands in exactly one shard, so a stale
#                        timing only skews the balance. The PASS line names
#                        the shard so a shard's pass never reads as a full
#                        run.
#   SCRIPTS_SUITE_JOBS   how many suite processes a sharded run has at once
#                        (default: the core count, at most 4); a malformed
#                        value is a usage error, checked only on a sharded
#                        run. Unsharded and `--` runs ignore it: they run one
#                        suite at a time and stop at the first failure.
#   A sharded run starts with its split suites (SCRIPTS_SPLIT_SUITES), which
#   run their own cases side by side. It runs them one at a time, each with
#   FREESIDE_SUITE_WORKERS and FREESIDE_UPDATE_TEST_JOBS set to the whole
#   limit; test-mac-release.sh reads neither and always uses six threads. Then
#   it runs the rest side by side, longest first, each with both set to 1.
#   Lanes claim a suite with a noclobber redirect, not mkdir, because the
#   mkdir in Ubuntu 26.04 can succeed for two racing callers.
#   Each suite's start prints at once, so a hung run shows which suites it
#   was running. After the last suite ends, it prints each suite's
#   output whole, in name order, followed by the seconds it took, which is
#   where to read new values for SCRIPTS_SUITE_SECONDS. A failing suite stops
#   no other; the failed ones are named at the end and the step exits 1. A
#   hangup, interrupt, or termination signal passes on to the running suites,
#   and the run ends once they have cleaned up.
#   Arguments after `scripts [step...] --` select specific scripts/test-*.sh
#   suites for the `suites` step, accepting test-<name>.sh,
#   scripts/test-<name>.sh, or ./scripts/test-<name>.sh, preserving given
#   order and deduplicating repeats. `suites` must be among the selected
#   steps (including the default full step list of `scripts -- <suite>...`),
#   at least one suite must follow `--`, every argument must name an
#   existing scripts/test-*.sh file, and SCRIPTS_SUITE_SHARD cannot be
#   combined with `--`. The PASS line names the normalized basenames after
#   `--` so a targeted run never reads as a full one.
#
# Convergence runs:
#   CONVERGENCE_ALL_TESTS  non-empty runs every Swift test suite in the
#                          convergence pass (run-convergence.sh --all-tests),
#                          not only FreesideConvergenceTests; CI sets it when
#                          the app component is selected
#   CONVERGENCE_SKIP_BUILD non-empty runs `swift test --skip-build` against
#                          the test bundle already in app/.build
#                          (run-convergence.sh --skip-build); CI sets it
#                          only on an exact Swift build cache hit for a run
#                          without the app component
#   CONVERGENCE_HARNESS    a prebuilt freeside-signet-dev to launch instead
#                          of building one (run-convergence.sh --harness);
#                          CI sets it only on an exact hit of the
#                          convergence harness cache, keyed on daemon/'s
#                          git tree
#   CONVERGENCE_NO_DEBUG_INFO
#                          non-empty builds and runs the Swift tests with
#                          `-debug-info-format none`
#                          (run-convergence.sh --no-debug-info); only CI
#                          sets it, matching app-ci.yml's cached build
#   CONVERGENCE_FIXED_SWIFT_ENV
#                          non-empty runs the Swift build in the fixed
#                          environment of scripts/swift-fixed-env.sh
#                          (run-convergence.sh --fixed-swift-env); only CI
#                          sets it, matching app-ci.yml's cached build
#   CONVERGENCE_SCREENSHOT_SHARDS
#                          with CONVERGENCE_ALL_TESTS, the number of
#                          concurrent slices the screenshot regression
#                          matrix renders as; default the smaller of the
#                          core count and 2, and 1 runs it whole
#   CONVERGENCE_TEST_TIMEOUT
#                          with CONVERGENCE_ALL_TESTS, seconds before
#                          run-convergence.sh stops stalled swift test runs,
#                          prints their process tree and logs, and exits 1
#                          (default 1200)
#
# Ephemeral client runs:
#   EPHEMERAL_FREESIDED    a prebuilt freesided to launch instead of
#                          building one (run-ephemeral-client.sh
#                          --freesided); CI sets it only on an exact hit of
#                          the convergence harness cache, keyed on daemon/'s
#                          git tree
#   EPHEMERAL_SKIP_BUILD   non-empty runs `swift test --skip-build` against
#                          the test bundle already in app/.build
#                          (run-ephemeral-client.sh --skip-build); CI sets
#                          it after the convergence pass has built or
#                          restored that bundle
#
# The daemon's opt-in live suites are skipped by `go test` unless their
# environment is set (FREESIDE_PUBLISH_LIVE_TEST,
# FREESIDE_CLAUDE_TOKEN_LIVE_TEST, FREESIDE_CODEX_ENROLLMENT_LIVE_TEST,
# FREESIDE_MARKDOWN_LIVE_TEST, FREESIDE_DRIFT_REPLAY_LIVE_TEST,
# FREESIDE_CORDON_CODEX_LIVE_TEST); each test's skip message lists the rest
# of its environment. They are CI-blind by design.
#
# Exit codes:
#   0  every requested step passed
#   1  a step failed (its command's output says which), or no binary
#      of a pinned tool the steps need could be found
#   2  usage error: unknown component or step, malformed daemon test limit,
#      partition count, sandbox setting, or Go cache limit, a malformed
#      SCRIPTS_SUITE_SHARD or SCRIPTS_SUITE_JOBS, an unknown or invalid
#      scripts suite, or a misplaced `--` (anywhere but after `daemon test`
#      or `scripts [step...]`, with nothing after it, without `suites` among
#      selected `scripts` steps, or in a shard run)
set -euo pipefail

PROG=$(basename "$0")
ROOT=$(cd "$(dirname "$0")/.." && pwd)

APP_MACVERIFY=${APP_MACVERIFY:-}
SCRIPTS_SUITE_SECONDS='test-prod-onboard.sh:55 test-exit-root.sh:48 test-install-mac-app.sh:48 test-check.sh:41 test-freeside-update.sh:39 test-dev-instance.sh:26 test-daemon-test-shards.sh:25 test-exit-run-watchdog.sh:25 test-mac-release-build.sh:25 test-daemon-liveness-probe.sh:24 test-mac-release.sh:13 test-prune-actions-caches.sh:13 test-link-skills.sh:11 test-install-ios-app.sh:10 test-daemon-test-report.sh:9 test-freeside-submit.sh:7 test-check-proof-clauses.sh:6 test-file-unit-batch.sh:6 test-check-test-guards.sh:5 test-pre-commit.sh:5 test-read-host.sh:5 test-check-recipe-selectors.sh:4 test-move-app-authority-to-prod.sh:4 test-check-checkpoint.sh:3 test-check-migration-history.sh:3 test-go-cache-trim.sh:3 test-merge-result-audit.sh:3 test-perf-bench.sh:3 test-swift-scratch.sh:3 test-check-commit-messages.sh:2 test-check-vocabulary.sh:2 test-ci-run-durations.sh:2 test-link-plan-section-refs.sh:2 test-read-prod.sh:2 test-record-screenshots.sh:2 test-run-repo-guards.sh:2 test-supervised-paths.sh:2 test-swift-build-times.sh:2 test-check-blame-ignore-revs.sh:1 test-check-credential-literals.sh:1 test-check-skill-mirrors.sh:1 test-check-tier-a-paths.sh:1 test-convergence-phases.sh:1 test-cordoned-verify-bench.sh:1 test-landing-measures.sh:1 test-merge-result-audit-terminal.sh:1 test-mktemp-templates.sh:1 test-perf-xctrace.sh:1 test-rerun-unassigned-macs.sh:1 test-runtime-diff.sh:1 test-tier-a-lookup.sh:1 test-token-report.sh:1 test-verify-range-check.sh:1'
SCRIPTS_FIRST_SHARD_LINT_SECONDS=28
SCRIPTS_SPLIT_SUITES='test-install-mac-app.sh test-freeside-update.sh test-daemon-liveness-probe.sh test-mac-release.sh'
scripts_suite_shard=''
scripts_suite_jobs=1
scripts_suite_selected=()

COMPONENTS='daemon app api scripts convergence docs'
steps_for() { # <component>; prints the component's steps in default order
  case $1 in
    daemon) echo 'build test vet lint' ;;
    app) echo 'generate format test linux build-mac build-ios comment-tools ephemeral' ;;
    api) echo 'lint digest policy compat' ;;
    scripts) echo 'syntax shellcheck suites vocabulary tier-a-paths skill-mirrors credential-literals recipe-selectors test-guards trackercollect' ;;
    convergence) echo 'run' ;;
    docs) echo 'plan-links' ;;
    *) return 1 ;;
  esac
}

usage() {
  echo "usage: $PROG <component> [step...] | $PROG daemon test -- <go test argument>... | $PROG scripts [step...] -- <suite>... | $PROG --list" >&2
  exit 2
}

list() {
  local c
  for c in $COMPONENTS; do
    printf '%-12s %s\n' "$c" "$(steps_for "$c")"
  done
}

run() { # <command...>; echoes then runs it from the current directory
  printf '+ %s\n' "$*" >&2
  "$@"
}

in_dir() { # <dir> <command...>; runs the command inside <dir>
  local dir=$1
  shift
  printf '+ (cd %s && %s)\n' "$dir" "$*" >&2
  (cd "$dir" && "$@")
}

# --- pinned tools ----------------------------------------------------------

pinned_tool=()

pinned_tool_fault() {
  local tool=$1 pin=$2 bin=$3 ask=--version dir=$ROOT out version='' built='' go_line=''
  case $tool in
    vacuum) ask=version ;;
    golangci-lint) dir=$ROOT/daemon ;;
  esac
  if ! out=$(cd "$dir" && MISE_AUTO_INSTALL=0 "$bin" "$ask"); then
    echo "its $ask failed"
    return
  fi
  case $tool in
    shellcheck) version=$(sed -n 's/^version: //p' <<<"$out") ;;
    vacuum) version=$out ;;
    golangci-lint)
      read -r version built <<<"$(sed -nE 's/^.*has version v?([^ ]+) built with go([0-9]+\.[0-9]+).*$/\1 \2/p' <<<"$out")"
      ;;
  esac
  if [[ -z $version ]]; then
    echo "its $ask names no version"
  elif [[ $version != "$pin" ]]; then
    echo "it is version $version"
  elif [[ $tool == golangci-lint ]]; then
    go_line=$(awk '$1 == "go" { print $2 }' "$ROOT/daemon/go.mod")
    if [[ ! $go_line =~ ^([0-9]+)\.([0-9]+)(\.[0-9]+)?$ ]]; then
      echo "$PROG: expected one 'go <major>.<minor>[.<patch>]' line in $ROOT/daemon/go.mod, found: ${go_line:-none}" >&2
      exit 1
    fi
    if ((${built%.*} < BASH_REMATCH[1] || (${built%.*} == BASH_REMATCH[1] && ${built#*.} < BASH_REMATCH[2]))); then
      echo "it was built with Go $built, and daemon/go.mod needs ${BASH_REMATCH[1]}.${BASH_REMATCH[2]} or later"
    fi
  fi
}

use_pinned_tool() {
  local tool=$1 override=$2 pin bin path_fault mise_fault
  if [[ -n ${!override:-} ]]; then
    # shellcheck disable=SC2206 # an override may carry arguments
    pinned_tool=(${!override})
    return
  fi
  pin=$(sed -n "s/^$tool = \"\([^\"]*\)\"$/\1/p" "$ROOT/mise.toml")
  if [[ -z $pin ]]; then
    echo "$PROG: $ROOT/mise.toml pins no $tool version" >&2
    exit 1
  fi

  if ! bin=$(command -v "$tool"); then
    path_fault="no $tool on PATH"
  else
    path_fault=$(pinned_tool_fault "$tool" "$pin" "$bin")
    if [[ -z $path_fault ]]; then
      pinned_tool=("$bin")
      return
    fi
    path_fault="$bin: $path_fault"
  fi

  if ! command -v mise >/dev/null; then
    mise_fault='no mise on PATH'
  elif ! (cd "$ROOT" && MISE_LOCKED=1 mise install "$tool") >&2; then
    mise_fault="mise install $tool failed"
  elif ! bin=$(cd "$ROOT" && mise which "$tool"); then
    mise_fault="mise which $tool failed"
  else
    mise_fault=$(pinned_tool_fault "$tool" "$pin" "$bin")
    if [[ -z $mise_fault ]]; then
      pinned_tool=("$bin")
      return
    fi
    mise_fault="$bin: $mise_fault"
  fi

  {
    echo "$PROG: this needs $tool $pin, the version mise.toml pins."
    echo "  PATH: $path_fault"
    echo "  mise: $mise_fault"
    echo "Install mise (https://mise.jdx.dev) and run this again, put $tool $pin first on PATH,"
    echo "or set $override=<command> to run another binary unchecked."
  } >&2
  exit 1
}

# --- daemon ---------------------------------------------------------------

daemon_build() {
  in_dir "$ROOT/daemon" go build ./...
  [[ -z ${DAEMON_BUILD_NATIVE_ONLY:-} ]] || return 0
  in_dir "$ROOT/daemon" env CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
    go build -o /dev/null ./cmd/freeside-export
  in_dir "$ROOT/daemon" env CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
    go build -o /dev/null ./cmd/freeside-commit-plan
}

daemon_verification_settings() {
  daemon_test_plan_flags=()
  if [[ ${DAEMON_VERIFY:-} == 1 ]]; then
    if [[ -n ${TMPDIR:-} && $PATH == "${TMPDIR%/*}/tools:"* &&
          ${MISE_STATE_DIR:-} == "${TMPDIR%/*}/mise-state" &&
          -x ${TMPDIR%/*}/tools/freeside-commit-plan ]]; then
      export GOFLAGS=-p=4 GOMAXPROCS=8 GOGC=200
      daemon_test_plan_flags=(--cordoned)
    else
      export GOFLAGS=-p=2 GOMEMLIMIT=768MiB
    fi
  fi
}

daemon_test_shard_mode() {
  [[ ${DAEMON_TEST_SHARD_KIND+x}${DAEMON_TEST_SHARD_INDEX+x}${DAEMON_TEST_SHARD_COUNT+x}${DAEMON_TEST_INTEGRATION_SHARDS+x}${DAEMON_TEST_EVIDENCE_DIR+x} ]]
}

# daemon_test_spawn <command...>: starts the command in the background from
# daemon/. Bash starts a background command with SIGINT and SIGQUIT ignored,
# and go test's compilers and test binaries would inherit that, so Ctrl-C
# would leave them running outside the slot; restoring the defaults lets it
# end every invocation, as it ended the single foreground go test. $! names
# the command itself, since each layer execs the next.
daemon_test_spawn() {
  (cd "$ROOT/daemon" && exec python3 -c 'import os, signal, sys
signal.signal(signal.SIGINT, signal.SIG_DFL)
signal.signal(signal.SIGQUIT, signal.SIG_DFL)
os.execvp(sys.argv[1], sys.argv[1:])' "$@") &
}

# daemon_test_partitioned <count> <log dir>: runs a full local test step as
# one go test of every package but internal/integration, beside <count>
# concurrent -run partitions of that package, which alone would set the wall
# time. The partition logs print whole after every invocation ends, so
# concurrent failures never interleave. Returns the first non-zero exit code
# in launch order.
daemon_test_partitioned() {
  local count=$1 logs=$2 plan kind package pattern integration='' rest=() patterns=()
  local go_test=(${daemon_test_sandbox[@]+"${daemon_test_sandbox[@]}"} go test -timeout 30m)
  local pids=() pid i code rc=0
  plan=$(in_dir "$ROOT" python3 scripts/daemon-test-shards.py local --count "$count" \
    ${daemon_test_plan_flags[@]+"${daemon_test_plan_flags[@]}"}) || return 1
  while read -r kind package pattern; do
    case $kind in
      rest) rest+=("$package") ;;
      integration)
        integration=$package
        patterns+=("$pattern")
        ;;
      *) echo "daemon test: unexpected partition line: $kind $package" >&2; return 1 ;;
    esac
  done <<<"$plan"
  if ((${#rest[@]} == 0)) || [[ ${#patterns[@]} != "$count" ]]; then
    echo "daemon test: the partition plan lacks a package list or an integration partition" >&2
    return 1
  fi
  mkdir -p "$logs" || return 1
  echo "daemon test: $integration runs as $count -run partitions; their output follows the run" >&2
  printf '+ (cd %s && %s)\n' "$ROOT/daemon" "${go_test[*]} ${rest[*]}" >&2
  daemon_test_spawn "${go_test[@]}" "${rest[@]}"
  pids+=($!)
  # No command echo: a partition's -run pattern can run to kilobytes.
  for ((i = 0; i < count; i++)); do
    daemon_test_spawn "${go_test[@]}" -run "${patterns[i]}" "$integration" \
      >"$logs/$((i + 1)).log" 2>&1
    pids+=($!)
  done
  for pid in "${pids[@]}"; do
    code=0
    wait "$pid" || code=$?
    ((rc != 0)) || rc=$code
  done
  for ((i = 1; i <= count; i++)); do
    echo "== $integration partition $i/$count" >&2
    cat "$logs/$i.log"
  done
  return "$rc"
}

# daemon_test_run <decoy>: runs the selected tests; a partitioned full run
# keeps its logs under <decoy>, which the decoy comparison never reads.
daemon_test_run() {
  local args=(./...)
  ((${#daemon_test_args[@]} == 0)) || args=("${daemon_test_args[@]}")
  if ! daemon_test_shard_mode; then
    # A slot under a limit above 1 owns only its share of the machine, and
    # each partition would take that whole share; an explicit count wins.
    local partitions=$daemon_test_partitions
    if [[ -n $daemon_test_slot && $daemon_test_limit != 1 && ! ${DAEMON_TEST_INTEGRATION_PARTITIONS+x} ]]; then
      partitions=1
    fi
    if [[ $partitions != 1 ]]; then
      daemon_test_partitioned "$partitions" "$1/partitions"
    else
      # A caller's -timeout after -- comes later and wins.
      in_dir "$ROOT/daemon" ${daemon_test_sandbox[@]+"${daemon_test_sandbox[@]}"} \
        go test -timeout 30m "${args[@]}"
    fi
    return
  fi
  if ((${#daemon_test_args[@]} != 0)); then
    echo "daemon test: go test arguments after '--' don't apply in shard mode" >&2
    return 2
  fi
  local kind=${DAEMON_TEST_SHARD_KIND:-} index=${DAEMON_TEST_SHARD_INDEX:-}
  local count=${DAEMON_TEST_SHARD_COUNT:-} integration=${DAEMON_TEST_INTEGRATION_SHARDS:-}
  if [[ ! $kind =~ ^(rest|freesided|store|engine|publish|daemoncompose|signet-cordon|integration|darwin)$ || ! $index =~ ^[1-9][0-9]*$ ||
        ! $count =~ ^[1-9][0-9]*$ || ! $integration =~ ^[1-9][0-9]*$ ||
        -z ${DAEMON_TEST_EVIDENCE_DIR:-} ]]; then
    echo 'daemon test: require shard kind, index, count, integration count, and evidence directory together' >&2
    return 2
  fi
  in_dir "$ROOT" python3 scripts/daemon-test-shards.py run --kind "$kind" \
    --index "$index" --count "$count" --integration-count "$integration" \
    --evidence-dir "$DAEMON_TEST_EVIDENCE_DIR"
}

daemon_test_take_slot() {
  local limit=${DAEMON_TEST_MAX_RUNS-1}
  if [[ ! ${DAEMON_TEST_MAX_RUNS+x} && -n ${CI:-} ]]; then limit=0; fi
  if [[ ! $limit =~ ^[0-9]+$ ]]; then
    echo 'daemon test: DAEMON_TEST_MAX_RUNS must be a non-negative integer' >&2
    return 2
  fi
  # Strip leading zeroes so Bash never treats the limit as octal.
  limit=${limit#"${limit%%[!0]*}"}
  limit=${limit:-0}
  [[ $limit != 0 ]] || return 0
  local state=${DAEMON_TEST_STATE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/freeside/daemon-test}
  local slot file rc pid waited=0
  if ! command -v python3 >/dev/null; then
    echo 'daemon test: python3 unavailable; running without the limit' >&2
    return 0
  fi
  if ! mkdir -p "$state/slots" 2>/dev/null; then
    echo "daemon test: cannot create $state/slots; running without the limit" >&2
    return 0
  fi
  while :; do
    for ((slot=1; ; slot++)); do
      # Compare decimal strings so a large valid limit cannot overflow Bash.
      # shellcheck disable=SC2071 # Equal-length decimal strings sort numerically.
      [[ ${#slot} -lt ${#limit} || ( ${#slot} -eq ${#limit} &&
        ( $slot < "$limit" || $slot == "$limit" ) ) ]] || break
      file=$state/slots/$slot
      if ! ( : >>"$file" ) 2>/dev/null; then
        echo "daemon test: cannot open $file; running without the limit" >&2
        return 0
      fi
      exec 9>>"$file"
      # flock belongs to the open file description: Python can exit while
      # this shell holds the lock. lockf would release it with Python.
      if python3 -c 'import errno, fcntl, sys
try:
    fcntl.flock(9, fcntl.LOCK_EX | fcntl.LOCK_NB)
except OSError as e:
    sys.exit(75 if e.errno in (errno.EACCES, errno.EAGAIN) else 1)
' 2>/dev/null; then
        # $$ names the outer script, not this lock-holding subshell. Bash
        # 3.2 lacks BASHPID; an exec'd child can report its parent's PID.
        pid=${BASHPID:-$(exec sh -c 'echo "$PPID"')}
        printf 'run PID %s: %s\n' "$pid" "$ROOT" >"$file"
        daemon_test_slot=$file
        daemon_test_limit=$limit
        return 0
      else
        rc=$?
      fi
      exec 9>&-
      if [[ $rc != 75 ]]; then
        echo "daemon test: cannot lock $file; running without the limit" >&2
        return 0
      fi
    done
    if ((waited % 30 == 0)); then
      echo "daemon test: waiting for a slot (limit $limit, state $state); DAEMON_TEST_MAX_RUNS=0 disables the limit" >&2
      for ((slot=1; ; slot++)); do
        # shellcheck disable=SC2071 # Equal-length decimal strings sort numerically.
        [[ ${#slot} -lt ${#limit} || ( ${#slot} -eq ${#limit} &&
          ( $slot < "$limit" || $slot == "$limit" ) ) ]] || break
        printf '  slot %s: %s\n' "$slot" "$(cat "$state/slots/$slot")" >&2
      done
    fi
    sleep 1
    waited=$((waited + 1))
  done
}

# daemon_test_gomaxprocs: exports GOMAXPROCS as the held slot's share of the
# cores, cores / limit rounded up with a floor of 2, so go's -p, each test
# binary's -parallel, and its runtime threads shrink together. A caller's
# GOMAXPROCS wins, and a limit of 1 keeps Go's default.
daemon_test_gomaxprocs() {
  local cores limit=$daemon_test_limit
  [[ -n $daemon_test_slot && $limit != 1 && ! ${GOMAXPROCS+x} ]] || return 0
  cores=$(getconf _NPROCESSORS_ONLN 2>/dev/null) || cores=''
  if [[ ! $cores =~ ^[1-9][0-9]*$ ]]; then
    echo "daemon test: cannot count cores; keeping Go's GOMAXPROCS" >&2
    return 0
  fi
  # Compare decimal strings: a valid limit can overflow Bash arithmetic.
  # shellcheck disable=SC2071 # Equal-length decimal strings sort numerically.
  if [[ ${#limit} -gt ${#cores} || ( ${#limit} -eq ${#cores} &&
      ( $limit > "$cores" || $limit == "$cores" ) ) ]]; then
    GOMAXPROCS=2
  else
    GOMAXPROCS=$(( (cores + limit - 1) / limit ))
    ((GOMAXPROCS >= 2)) || GOMAXPROCS=2
  fi
  export GOMAXPROCS
}

daemon_test_use_real_git() {
  [[ -z ${CI:-} ]] || return 0
  [[ $(uname -s) == Darwin && $(command -v git) == /usr/bin/git ]] || return 0
  local real prefix state dir entry helpers
  real=$(xcrun -f git 2>/dev/null) || return 0
  [[ $real == */bin/git && -x $real ]] || return 0
  prefix=${real%/bin/git}
  state=${DAEMON_TEST_STATE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/freeside/daemon-test}
  dir=$state/git$prefix
  if ! mkdir -p "$dir/bin" 2>/dev/null; then
    echo "daemon test: cannot create $dir/bin; keeping git PATH" >&2
    return 0
  fi
  # Git locates helpers/config relative to its invocation path, without
  # resolving symlinks. Mirror its prefix, not just the binary. Never remove
  # entries: concurrent builders add only missing links, with bin/git last.
  for entry in "$prefix"/*; do
    [[ ${entry##*/} != bin ]] || continue
    if [[ ! -e $dir/${entry##*/} && ! -L $dir/${entry##*/} ]]; then
      if ! ln -s "$entry" "$dir/${entry##*/}" 2>/dev/null &&
          [[ ! -L $dir/${entry##*/} ]]; then
        echo "daemon test: cannot link $entry; keeping git PATH" >&2
        return 0
      fi
    fi
  done
  if [[ ! -e $dir/bin/git ]]; then
    if ! ln -s "$real" "$dir/bin/git" 2>/dev/null && [[ ! -L $dir/bin/git ]]; then
      echo "daemon test: cannot link $real; keeping git PATH" >&2
      return 0
    fi
  fi
  helpers=$("$dir/bin/git" --exec-path 2>/dev/null) || helpers=''
  if [[ ! -x $helpers/git ]]; then
    echo 'daemon test: git helper directory unavailable; keeping git PATH' >&2
    return 0
  fi
  # A stable PATH lets Go reuse cached tests that read this environment input.
  export PATH="$dir/bin:$PATH"
}

# daemon_test_decoy <dir>: builds the decoy under <dir>: a repository with one
# empty commit and a linked worktree, plus a copy of its .git to compare with.
# Test builds stamp version control through `git status`, which reads the
# developer's global config; the local pins keep its index caches from
# writing to the decoy.
daemon_test_decoy() {
  local dir=$1
  local git=(env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git
    -c init.defaultBranch=main -c user.name=decoy -c user.email=decoy@test.invalid)
  rm -rf "$dir" && mkdir -p "$dir" &&
    "${git[@]}" init -q "$dir/repo" &&
    "${git[@]}" -C "$dir/repo" config core.untrackedCache false &&
    "${git[@]}" -C "$dir/repo" config core.fsmonitor false &&
    "${git[@]}" -C "$dir/repo" config core.splitIndex false &&
    "${git[@]}" -C "$dir/repo" commit -q --allow-empty -m decoy &&
    "${git[@]}" -C "$dir/repo" worktree add -q "$dir/wt" -b wt &&
    cp -R "$dir/repo/.git" "$dir/before"
}

# daemon_test_remove_tmp <dir>: removes a slot's test TMPDIR or HOME. A test
# killed by its timeout skips its cleanup and can leave read-only
# directories, which would make rm fail on every later run in that slot.
# Neither chmod -R nor rm -rf follows a symbolic link inside <dir>, and a
# test that replaced <dir> itself with a link loses only the link. It refuses
# any path but an absolute <slot>.tmp.noindex or <slot>.home.noindex, so a
# mistake upstream can't aim it anywhere else.
daemon_test_remove_tmp() {
  if [[ ! $1 =~ ^/.*/slots/[1-9][0-9]*\.(tmp|home)\.noindex$ ]]; then
    echo "daemon test: refusing to remove '$1', which is not a slot's scratch directory" >&2
    return 1
  fi
  if [[ -L $1 ]]; then
    rm -f "$1"
    return
  fi
  chmod -R u+rwX "$1" 2>/dev/null || :
  rm -rf "$1"
}

# daemon_test_live_variable: prints the first exported opt-in live-suite
# variable (a name that starts with FREESIDE_ and contains _LIVE) that is set
# and non-empty. Live suites need the real home, so such a run keeps it.
daemon_test_live_variable() {
  local name
  for name in $(compgen -e); do
    if [[ $name == FREESIDE_* && ${name#FREESIDE} == *_LIVE* && -n ${!name} ]]; then
      printf '%s\n' "$name"
      return 0
    fi
  done
}

# daemon_test_read_go_env: sets daemon_test_gocache, daemon_test_gomodcache,
# daemon_test_gopath, and daemon_test_goenv from go env while HOME is still
# the caller's. Exporting them keeps a slot HOME from moving Go's caches,
# module and toolchain downloads, and `go env -w` settings.
daemon_test_read_go_env() {
  local out lines=() line
  # The trailing marker keeps empty trailing values countable.
  if ! out=$(cd "$ROOT/daemon" && go env GOCACHE GOMODCACHE GOPATH GOENV && echo end); then
    echo 'daemon test: go env failed; cannot keep the Go caches under the slot HOME' >&2
    return 1
  fi
  while IFS= read -r line; do lines+=("$line"); done <<<"$out"
  if ((${#lines[@]} != 5)) || [[ ${lines[4]} != end ]]; then
    echo "daemon test: go env printed an unexpected answer: $out" >&2
    return 1
  fi
  daemon_test_gocache=${lines[0]} daemon_test_gomodcache=${lines[1]}
  daemon_test_gopath=${lines[2]} daemon_test_goenv=${lines[3]}
}

daemon_test_read_mise_dirs() {
  daemon_test_mise_data=${MISE_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/mise}
  daemon_test_mise_config=${MISE_CONFIG_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/mise}
}

daemon_test_export_home() {
  export HOME=$1 GOCACHE=$daemon_test_gocache GOMODCACHE=$daemon_test_gomodcache \
    GOPATH=$daemon_test_gopath GOENV=$daemon_test_goenv \
    MISE_DATA_DIR=$daemon_test_mise_data MISE_CONFIG_DIR=$daemon_test_mise_config
}

# daemon_test_read_sandbox: checks DAEMON_TEST_SANDBOX, unset, 0, or 1.
# Dispatch calls it before any daemon step, so a bad value stops `check.sh
# daemon` before go build runs.
daemon_test_read_sandbox() {
  case ${DAEMON_TEST_SANDBOX-1} in
    0|1) ;;
    *)
      echo 'daemon test: DAEMON_TEST_SANDBOX must be 0 or 1' >&2
      return 2
      ;;
  esac
}

# daemon_test_resolve <dir>: prints <dir> with every symbolic link resolved,
# since the sandbox matches resolved paths.
daemon_test_resolve() { (cd "$1" 2>/dev/null && pwd -P); }

# daemon_test_start_sandbox <home> <tmp> <decoy>: on macOS, sets
# daemon_test_sandbox to the sandbox-exec prefix that denies the tests file
# writes outside the Go caches and the held slot's directories
# (scripts/daemon-test.sb). It leaves the prefix empty, with a notice, under
# DAEMON_TEST_SANDBOX=0 or inside an enclosing sandbox, which refuses to
# apply a nested one; any other failure to apply it fails the step.
daemon_test_start_sandbox() {
  local key dir resolved params=() prefix out
  [[ $(uname -s) == Darwin ]] && ! daemon_test_shard_mode || return 0
  if [[ ${DAEMON_TEST_SANDBOX-} == 0 ]]; then
    echo 'daemon test: DAEMON_TEST_SANDBOX=0; running the tests without the sandbox' >&2
    return 0
  fi
  # Go creates its caches on first use; the sandbox needs them to resolve.
  if ! mkdir -p "$daemon_test_gocache" "$daemon_test_gomodcache"; then
    echo 'daemon test: cannot create the Go caches the sandbox allows' >&2
    return 1
  fi
  for key in REAL_HOME GOCACHE GOMODCACHE SLOT_HOME SLOT_TMP SLOT_DECOY; do
    case $key in
      REAL_HOME) dir=$HOME ;;
      GOCACHE) dir=$daemon_test_gocache ;;
      GOMODCACHE) dir=$daemon_test_gomodcache ;;
      SLOT_HOME) dir=$1 ;;
      SLOT_TMP) dir=$2 ;;
      SLOT_DECOY) dir=$3 ;;
    esac
    if [[ $dir != /* ]] || ! resolved=$(daemon_test_resolve "$dir"); then
      echo "daemon test: cannot resolve $key ('$dir') for the test sandbox" >&2
      return 1
    fi
    params+=(-D "$key=$resolved")
  done
  prefix=(sandbox-exec -f "$ROOT/scripts/daemon-test.sb" "${params[@]}")
  if ! out=$("${prefix[@]}" /usr/bin/true 2>&1); then
    if [[ $out == *'sandbox_apply: Operation not permitted'* ]]; then
      echo "daemon test: already inside a sandbox; running the tests without check.sh's own" >&2
      return 0
    fi
    echo 'daemon test: cannot apply the test sandbox:' >&2
    printf '%s\n' "$out" >&2
    return 1
  fi
  daemon_test_sandbox=("${prefix[@]}")
}

# daemon_test_read_partitions: sets daemon_test_partitions, the integration
# partition count of a full local run; shard and narrow runs ignore the
# setting and run as one invocation. Dispatch calls it before any daemon
# step, so a bad value stops `check.sh daemon` before go build runs.
daemon_test_read_partitions() {
  daemon_test_partitions=1
  if daemon_test_shard_mode || ((${#daemon_test_args[@]} != 0)); then return 0; fi
  local count=${DAEMON_TEST_INTEGRATION_PARTITIONS-3}
  # Strip leading zeroes so Bash never treats the count as octal.
  [[ ! $count =~ ^[0-9]+$ ]] || count=${count#"${count%%[!0]*}"}
  if [[ ! $count =~ ^[1-9][0-9]*$ ]]; then
    echo 'daemon test: DAEMON_TEST_INTEGRATION_PARTITIONS must be a positive integer' >&2
    return 2
  fi
  daemon_test_partitions=$count
}

daemon_test_read_heartbeat() {
  local seconds=${DAEMON_TEST_HEARTBEAT_SECONDS-60}
  [[ ! $seconds =~ ^[0-9]+$ ]] || seconds=${seconds#"${seconds%%[!0]*}"}
  if [[ ! $seconds =~ ^[1-9][0-9]*$ ]]; then
    echo 'daemon test: DAEMON_TEST_HEARTBEAT_SECONDS must be a positive integer' >&2
    return 2
  fi
  daemon_test_heartbeat_seconds=$seconds
}

daemon_test_heartbeat() {
  local interval=$1 start=$SECONDS sleeper=''
  trap 'kill "$sleeper" 2>/dev/null || :; exit 0' TERM
  while :; do
    sleep "$interval" >/dev/null 2>&1 &
    sleeper=$!
    wait "$sleeper" || exit 0
    echo "daemon test: still running after $((SECONDS - start))s" >&2
  done
}

# daemon_gocache_read_limit: sets daemon_gocache_limit, the Go build cache
# cap in gigabytes, 0 for off. Dispatch calls it before any daemon step, so
# a bad value stops `check.sh daemon` before go runs.
daemon_gocache_read_limit() {
  local limit=${FREESIDE_GOCACHE_LIMIT_GB-40}
  if [[ ! ${FREESIDE_GOCACHE_LIMIT_GB+x} && -n ${CI:-} ]]; then limit=0; fi
  if [[ ! $limit =~ ^[0-9]+$ ]]; then
    echo 'daemon: FREESIDE_GOCACHE_LIMIT_GB must be a non-negative integer' >&2
    return 2
  fi
  # Strip leading zeroes so Bash never treats the limit as octal.
  limit=${limit#"${limit%%[!0]*}"}
  daemon_gocache_limit=${limit:-0}
}

# daemon_trim_go_cache: trims the Go build cache to daemon_gocache_limit
# (see the header). It is upkeep, not a check, so every failure is a notice
# and never fails the run.
daemon_trim_go_cache() {
  [[ $daemon_gocache_limit != 0 ]] || return 0
  local cache
  if ! command -v python3 >/dev/null; then
    echo 'daemon: python3 unavailable; skipping the Go cache trim' >&2
    return 0
  fi
  if ! cache=$(cd "$ROOT/daemon" && go env GOCACHE) || [[ -z $cache || $cache == off ]] ||
      [[ ! -d $cache ]]; then
    echo "daemon: no Go build cache directory (go env GOCACHE: '${cache:-}'); skipping the trim" >&2
    return 0
  fi
  # Nine zeroes appended as text: Bash arithmetic would overflow a large
  # limit, and Python's integers don't.
  if ! python3 "$ROOT/scripts/go-cache-trim.py" --cache "$cache" \
      --limit-bytes "${daemon_gocache_limit}000000000" \
      --state "${XDG_CACHE_HOME:-$HOME/.cache}/freeside/go-cache-trim"; then
    echo 'daemon: the Go cache trim failed; continuing' >&2
  fi
}

daemon_test() (
  local vars decoy tmp='' home='' live rc=0
  daemon_test_slot='' daemon_test_limit='' daemon_test_sandbox=()
  if ((${#daemon_test_plan_flags[@]})); then
    export PATH=${PATH#*:}
  fi
  daemon_test_use_real_git
  daemon_test_take_slot
  # An ambient repository (GIT_DIR from `git rebase -x`) must reach neither
  # the decoy's setup nor the tests.
  vars=$(git rev-parse --local-env-vars) || return 1
  # shellcheck disable=SC2086 # One variable name per line.
  unset $vars
  if [[ -n $daemon_test_slot ]]; then
    decoy=$daemon_test_slot.decoy
    # Spotlight skips a directory whose name ends in .noindex.
    tmp=$daemon_test_slot.tmp.noindex
    live=$(daemon_test_live_variable)
    if [[ -n $live ]]; then
      echo "daemon test: $live is set; the tests keep the inherited HOME and run without the sandbox" >&2
    else
      home=$daemon_test_slot.home.noindex
    fi
  else
    decoy=$(mktemp -d "${TMPDIR:-/tmp}/freeside-decoy.XXXXXX") || return 1
  fi
  # Each fixture resolves a relative GIT_DIR against its own directory.
  [[ $decoy == /* ]] || decoy=$PWD/$decoy
  [[ -z $tmp || $tmp == /* ]] || tmp=$PWD/$tmp
  [[ -z $home || $home == /* ]] || home=$PWD/$home
  if [[ -n $home ]]; then daemon_test_read_go_env || return 1; daemon_test_read_mise_dirs; fi
  trap 'rm -rf "$decoy"; [[ -z $tmp ]] || daemon_test_remove_tmp "$tmp"
    [[ -z $home ]] || daemon_test_remove_tmp "$home"' EXIT
  if ! daemon_test_decoy "$decoy"; then
    echo "daemon test: cannot build the decoy repository in $decoy" >&2
    return 1
  fi
  if [[ -n $tmp ]] && ! { daemon_test_remove_tmp "$tmp" && mkdir -p "$tmp"; }; then
    echo "daemon test: cannot create the test TMPDIR $tmp" >&2
    return 1
  fi
  if [[ -n $home ]] && ! { daemon_test_remove_tmp "$home" && mkdir -p "$home"; }; then
    echo "daemon test: cannot create the test HOME $home" >&2
    return 1
  fi
  if [[ -n $home ]]; then daemon_test_start_sandbox "$home" "$tmp" "$decoy" || return 1; fi
  # Bash 3.2 saves a redirection on another descriptor if applied to the
  # function call. Close it inside a subshell so orphaned children can't
  # inherit either the slot descriptor or a saved copy.
  ( exec 9>&-; export GIT_DIR=$decoy/repo/.git/worktrees/wt
    [[ -z $tmp ]] || export TMPDIR=$tmp
    [[ -z $home ]] || daemon_test_export_home "$home"
    daemon_test_gomaxprocs
    if ! daemon_test_shard_mode; then
      daemon_test_heartbeat "$daemon_test_heartbeat_seconds" &
      heartbeat=$!
      trap 'kill "$heartbeat" 2>/dev/null || :; wait "$heartbeat" 2>/dev/null || :' EXIT
    fi
    daemon_test_run "$decoy" ) || rc=$?
  if ! diff -r "$decoy/before" "$decoy/repo/.git" >"$decoy/diff" 2>&1; then
    echo 'daemon test: a test wrote to the decoy repository through the inherited GIT_DIR; build fixture git environments from gitenv.Scrubbed():' >&2
    cat "$decoy/diff" >&2
    ((rc != 0)) || rc=1
  fi
  return "$rc"
)
# Keeps this checkout's cgo output apart from other checkouts'; see Daemon Go
# flags in the header. Hex keeps spaces and quotes in the path out of Go's flag
# splitting. The macro's name is prefixed because it reaches system headers.
daemon_checkout_cppflags() { # prints the caller's CGO_CPPFLAGS and the macro
  local hex
  hex=$(printf '%s' "$ROOT" | od -An -v -tx1 | tr -d ' \n')
  printf '%s' "${CGO_CPPFLAGS:+$CGO_CPPFLAGS }-DFREESIDE_CHECKOUT=$hex"
}
daemon_vet() {
  local cppflags
  cppflags=$(daemon_checkout_cppflags)
  in_dir "$ROOT/daemon" env CGO_CPPFLAGS="$cppflags" go vet ./...
}
daemon_lint() {
  local cppflags cache=${GOLANGCI_LINT_CACHE-${XDG_CACHE_HOME:-$HOME/.cache}/freeside/golangci-lint$ROOT}
  cppflags=$(daemon_checkout_cppflags)
  in_dir "$ROOT/daemon" env GOLANGCI_LINT_CACHE="$cache" CGO_CPPFLAGS="$cppflags" \
    "${pinned_tool[@]}" run
}

# --- app -------------------------------------------------------------------

app_generate() { in_dir "$ROOT/app" ./scripts/generate-api-client.sh; }
app_format() (
  cd "$ROOT/app"
  local files=(Package.swift CommentTools/Package.swift)
  while IFS= read -r -d '' file; do
    files+=("$file")
  done < <(find Sources Tests Apps CommentTools/Sources CommentTools/Tests -name '*.swift' \
    -not -path 'Sources/FreesideAPI/GeneratedSources/*' -print0)
  run xcrun swift-format lint --strict "${files[@]}"
)
app_swift_test() { # <package directory> <scratch name> [swift test argument...]
  local package=$1 name=$2 scratch flags=(--only-use-versions-from-resolved-file)
  shift 2
  # shellcheck source=app/scripts/swift-scratch.sh
  source "$ROOT/app/scripts/swift-scratch.sh"
  scratch=$(swift_scratch_path "$ROOT" "$name") || return
  [[ -z $APP_MACVERIFY ]] || flags+=(--disable-sandbox)
  [[ -z $scratch ]] || flags+=(--scratch-path "$scratch")
  in_dir "$ROOT/$package" swift test "${flags[@]}" "$@"
}
app_test() { app_swift_test app app; }
app_linux() { app_swift_test app app --filter 'FreesideAPITests|FreesideModelTests'; }
app_comment_tools() { app_swift_test app/CommentTools comment-tools; }
app_ephemeral() {
  in_dir "$ROOT" bash scripts/run-ephemeral-client.sh \
    ${EPHEMERAL_FREESIDED:+--freesided "$EPHEMERAL_FREESIDED"} \
    ${EPHEMERAL_SKIP_BUILD:+--skip-build}
}
xcodebuild_scheme() {
  local scheme=$1 destination=$2
  shift 2
  local options=(-project Freeside.xcodeproj -scheme "$scheme"
    -destination "$destination" -onlyUsePackageVersionsFromResolvedFile
    -skipPackageUpdates -skipPackagePluginValidation)
  local settings=(CODE_SIGNING_ALLOWED=NO COMPILER_INDEX_STORE_ENABLE=NO)
  if [[ -n $APP_MACVERIFY ]]; then
    # The executor's job directory holds the workspace, the seeded
    # source-packages/, and room for derived-data/ beside it.
    local job
    job=$(dirname "$ROOT")
    options+=(-derivedDataPath "$job/derived-data"
      -clonedSourcePackagesDirPath "$job/source-packages"
      -disablePackageRepositoryCache -scmProvider system -skipMacroValidation
      -IDEPackageSupportDisableManifestSandbox=YES
      -IDEPackageSupportDisablePluginExecutionSandbox=YES)
    # shellcheck disable=SC2016 # $(inherited) is xcodebuild's, not the shell's
    settings+=('OTHER_SWIFT_FLAGS=$(inherited) -disable-sandbox')
  else
    local scratch
    # shellcheck source=app/scripts/swift-scratch.sh
    source "$ROOT/app/scripts/swift-scratch.sh"
    scratch=$(swift_scratch_path "$ROOT" xcode-derived-data) || return
    options+=(-derivedDataPath "${scratch:-$ROOT/app/DerivedData/check}")
  fi
  in_dir "$ROOT/app" xcodebuild "${options[@]}" "${settings[@]}" "$@" build
}
app_build_mac() {
  xcodebuild_scheme FreesideMac 'platform=macOS' \
    -configuration Release ARCHS=arm64 ONLY_ACTIVE_ARCH=YES \
    SWIFT_OPTIMIZATION_LEVEL=-Onone SWIFT_WHOLE_MODULE_OPTIMIZATION=YES
}
app_build_ios() {
  # The generic simulator destination compiles dependencies for both arm64
  # and x86_64 unless both settings are given; this gate verifies source
  # compatibility and linkage on an arm64 host, not simulator distribution
  # (devlog/2026-07-15-2040-app-ci-runtime.md).
  xcodebuild_scheme FreesideIOS 'generic/platform=iOS Simulator' \
    ARCHS=arm64 ONLY_ACTIVE_ARCH=YES \
    DEBUG_INFORMATION_FORMAT=dwarf GCC_GENERATE_DEBUGGING_SYMBOLS=NO
}

# --- api -------------------------------------------------------------------

api_lint() {
  in_dir "$ROOT" "${pinned_tool[@]}" lint -r api/vacuum.ruleset.yaml -f api/functions \
    --details --fail-severity warn api/openapi.yaml
}
api_digest() { in_dir "$ROOT" bash scripts/api-contract-digest.sh --check; }
# api_compat fails a breaking contract change that leaves the spec's
# x-compatibility-level unchanged (api/README.md, Compatibility Level).
api_compat() { in_dir "$ROOT" bash scripts/api-compatibility-check.sh; }
# api_policy proves the lint's custom rules still fire: each fixture under
# api/testdata/policy/ names on its first line (`# expects-rule: <id>`) the
# one rule it breaks, and the step fails unless linting the fixture fails
# and reports that rule. Without it, a rule that silently stopped matching
# would pass the real spec forever. Fixture names never contain a rule id,
# because vacuum's output prints the file path.
api_policy() {
  local fixture rule out found=0
  for fixture in "$ROOT"/api/testdata/policy/*.yaml; do
    [ -e "$fixture" ] || continue
    found=1
    rule=$(sed -n '1s/^# expects-rule: //p' "$fixture")
    if [ -z "$rule" ]; then
      printf 'policy fixture %s has no expects-rule line\n' "$fixture" >&2
      return 1
    fi
    if out=$(in_dir "$ROOT" "${pinned_tool[@]}" lint -r api/vacuum.ruleset.yaml \
      -f api/functions --details --fail-severity warn \
      "${fixture#"$ROOT"/}" 2>&1); then
      printf 'policy fixture %s passed the lint; it must fail rule %s\n' \
        "$fixture" "$rule" >&2
      return 1
    fi
    case $out in
      *"$rule"*) printf 'policy fixture %s fails rule %s\n' "$fixture" "$rule" ;;
      *)
        printf '%s\n' "$out" >&2
        printf 'policy fixture %s failed without reporting rule %s\n' \
          "$fixture" "$rule" >&2
        return 1
        ;;
    esac
  done
  if [ "$found" -eq 0 ]; then
    echo 'no policy fixtures under api/testdata/policy/' >&2
    return 1
  fi
}

# --- scripts ---------------------------------------------------------------

shell_files() { # prints every maintained shell file
  printf '%s\n' "$ROOT"/scripts/*.sh "$ROOT"/app/scripts/*.sh "$ROOT"/.githooks/*
}
scripts_syntax() {
  local f
  while IFS= read -r f; do run bash -n "$f"; done < <(shell_files)
}
scripts_shellcheck() {
  local files=()
  while IFS= read -r f; do files+=("$f"); done < <(shell_files)
  in_dir "$ROOT" "${pinned_tool[@]}" "${files[@]}"
}
scripts_suite_read_shard() {
  if [[ ! $SCRIPTS_SUITE_SHARD =~ ^([1-9][0-9]{0,2})/([1-9][0-9]{0,2})$ ]] ||
      [ "${BASH_REMATCH[1]}" -gt "${BASH_REMATCH[2]}" ]; then
    echo "$PROG: SCRIPTS_SUITE_SHARD must be i/n with 1 <= i <= n <= 999, got '$SCRIPTS_SUITE_SHARD'" >&2
    exit 2
  fi
  scripts_suite_shard=$SCRIPTS_SUITE_SHARD
}
scripts_suite_read_jobs() {
  local cores
  if [ -z "${SCRIPTS_SUITE_JOBS+x}" ]; then
    cores=$(getconf _NPROCESSORS_ONLN 2>/dev/null) || cores=1
    [[ $cores =~ ^[1-9][0-9]*$ ]] || cores=1
    scripts_suite_jobs=$((cores < 4 ? cores : 4))
    return
  fi
  if [[ ! $SCRIPTS_SUITE_JOBS =~ ^[1-9][0-9]{0,2}$ ]]; then
    echo "$PROG: SCRIPTS_SUITE_JOBS must be a whole number from 1 to 999, got '$SCRIPTS_SUITE_JOBS'" >&2
    exit 2
  fi
  scripts_suite_jobs=$SCRIPTS_SUITE_JOBS
}
scripts_suites_longest_first() { # reads suite names; prints "<weight> <name>" lines
  awk -v seconds="$SCRIPTS_SUITE_SECONDS" -v split_suites="$SCRIPTS_SPLIT_SUITES" '
    BEGIN {
      n = split(seconds, pairs, " ")
      for (i = 1; i <= n; i++) {
        split(pairs[i], kv, ":")
        weight[kv[1]] = kv[2]
      }
      n = split(split_suites, names, " ")
      for (i = 1; i <= n; i++) weight[names[i]] *= 4
    }
    { print ($0 in weight ? weight[$0] : 1), $0 }
  ' |
    LC_ALL=C sort -k1,1nr -k2,2
}
scripts_suite_shard_members() { # <i/n>; prints shard i's suite names, longest first
  local t
  for t in "$ROOT"/scripts/test-*.sh; do basename "$t"; done |
    scripts_suites_longest_first |
    awk -v shard="${1%/*}" -v count="${1#*/}" -v lint="$SCRIPTS_FIRST_SHARD_LINT_SECONDS" '
      BEGIN { load[1] = lint * 4 }
      {
        best = 1
        for (s = 2; s <= count; s++) if (load[s] < load[best]) best = s
        load[best] += $1
        if (best == shard) print $2
      }
    '
}
scripts_suite_resolve_args() {
  local raw name t found existing seen
  scripts_suite_selected=()
  for raw in "$@"; do
    case $raw in
      ./scripts/*) name=${raw#./scripts/} ;;
      scripts/*) name=${raw#scripts/} ;;
      *) name=$raw ;;
    esac
    found=0
    if [[ $name =~ ^test-[^/]+\.sh$ ]]; then
      for t in "$ROOT"/scripts/test-*.sh; do
        if [ -f "$t" ] && [ "${t##*/}" = "$name" ]; then
          found=1
          break
        fi
      done
    fi
    if [ "$found" -eq 0 ]; then
      echo "$PROG: unknown scripts suite '$raw' (expected scripts/test-*.sh)" >&2
      exit 2
    fi
    seen=0
    if [ "${#scripts_suite_selected[@]}" -gt 0 ]; then
      for existing in "${scripts_suite_selected[@]}"; do
        if [ "$existing" = "$name" ]; then
          seen=1
          break
        fi
      done
    fi
    if [ "$seen" -eq 0 ]; then
      scripts_suite_selected+=("$name")
    fi
  done
}
scripts_suite_lane() { # <results dir> <workers per suite> <suite>...; runs each suite no other lane claimed
  local results=$1 workers=$2 name started rc
  shift 2
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  for name in "$@"; do
    (set -C && : >"$results/$name.claim") 2>/dev/null || continue
    echo "$PROG: started $name" >&2
    started=$SECONDS
    rc=0
    FREESIDE_SUITE_WORKERS=$workers FREESIDE_UPDATE_TEST_JOBS=$workers \
      bash "$ROOT/scripts/$name" \
      >"$results/$name.log" 2>&1 </dev/null || rc=$?
    echo $((SECONDS - started)) >"$results/$name.seconds"
    echo "$rc" >"$results/$name.rc"
  done
}
scripts_suite_lanes() { # <lane count> <scripts_suite_lane argument>...
  local count=$1 lane pid
  shift
  lane_pids=()
  set -m
  for ((lane = 0; lane < count; lane++)); do
    scripts_suite_lane "$@" &
    lane_pids+=("$!")
  done
  set +m
  for pid in "${lane_pids[@]}"; do wait "$pid" || :; done
  lane_pids=()
}
scripts_suite_stop_lanes() { # <signal>; passes it on, then waits for the lanes to clean up
  local pid tries=0
  [ "${#lane_pids[@]}" -gt 0 ] || return 0
  for pid in "${lane_pids[@]}"; do kill "-$1" -- "-$pid" 2>/dev/null || :; done
  for pid in "${lane_pids[@]}"; do
    while kill -0 -- "-$pid" 2>/dev/null; do
      if [ "$((tries += 1))" -gt 300 ]; then
        kill -KILL -- "-$pid" 2>/dev/null || :
        break
      fi
      sleep 0.1
    done
  done
}
scripts_suites_sharded() {
  local results members name names split whole failed
  results=$(mktemp -d)
  scripts_suite_results=$results
  lane_pids=()
  trap 'rm -rf "$scripts_suite_results"' EXIT
  trap 'scripts_suite_stop_lanes HUP; exit 129' HUP
  trap 'scripts_suite_stop_lanes INT; exit 130' INT
  trap 'scripts_suite_stop_lanes TERM; exit 143' TERM
  names=() split=() whole=() failed=()
  members=$(scripts_suite_shard_members "$scripts_suite_shard")
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    names+=("$name")
    case " $SCRIPTS_SPLIT_SUITES " in
      *" $name "*) split+=("$name") ;;
      *) whole+=("$name") ;;
    esac
  done <<<"$members"
  [ "${#names[@]}" -gt 0 ] || return 0
  if [ "${#split[@]}" -gt 0 ]; then
    scripts_suite_lanes 1 "$results" "$scripts_suite_jobs" "${split[@]}"
  fi
  if [ "${#whole[@]}" -gt 0 ]; then
    scripts_suite_lanes "$scripts_suite_jobs" "$results" 1 "${whole[@]}"
  fi
  while IFS= read -r name; do
    printf '+ bash %s\n' "$ROOT/scripts/$name" >&2
    cat "$results/$name.log" || :
    echo "$name took $(cat "$results/$name.seconds" || echo '?')s"
    [ "$(cat "$results/$name.rc")" = 0 ] || failed+=("$name")
  done <<<"$(printf '%s\n' "${names[@]}" | LC_ALL=C sort)"
  if [ "${#failed[@]}" -gt 0 ]; then
    echo "$PROG: scripts suites failed: ${failed[*]}" >&2
    return 1
  fi
}
scripts_suites() {
  local t name
  if [ "${#scripts_suite_selected[@]}" -gt 0 ]; then
    for name in "${scripts_suite_selected[@]}"; do
      run bash "$ROOT/scripts/$name"
    done
    return
  fi
  if [ -z "$scripts_suite_shard" ]; then
    for t in "$ROOT"/scripts/test-*.sh; do run bash "$t"; done
    return
  fi
  scripts_suites_sharded
}
scripts_vocabulary() { in_dir "$ROOT" bash scripts/check-vocabulary.sh; }
scripts_tier_a_paths() { in_dir "$ROOT" bash scripts/check-tier-a-paths.sh; }
scripts_skill_mirrors() { in_dir "$ROOT" bash scripts/check-skill-mirrors.sh; }
scripts_credential_literals() { in_dir "$ROOT" bash scripts/check-credential-literals.sh; }
scripts_recipe_selectors() { in_dir "$ROOT" python3 scripts/check-recipe-selectors.py; }
scripts_test_guards() { in_dir "$ROOT" python3 scripts/check-test-guards.py; }
scripts_trackercollect() {
  in_dir "$ROOT" go -C scripts/trackercollect build ./...
  in_dir "$ROOT" go -C scripts/trackercollect test ./...
  in_dir "$ROOT" go -C scripts/trackercollect vet ./...
}

# --- convergence -----------------------------------------------------------

convergence_run() {
  in_dir "$ROOT" bash scripts/run-convergence.sh ${CONVERGENCE_ALL_TESTS:+--all-tests} ${CONVERGENCE_HARNESS:+--harness "$CONVERGENCE_HARNESS"} \
    ${CONVERGENCE_SKIP_BUILD:+--skip-build} ${CONVERGENCE_NO_DEBUG_INFO:+--no-debug-info} \
    ${CONVERGENCE_FIXED_SWIFT_ENV:+--fixed-swift-env}
}

# --- docs ------------------------------------------------------------------

docs_plan_links() {
  # Every "Section N" citation in docs/plan.md must link to its heading
  # anchor and no citation or existing link may be broken; drop --check to
  # rewrite the links after a plan edit. The decision history's section
  # links must point at a current plan heading too: revisions moved there
  # from the plan's section 13 carry in-page anchors that only the plan has.
  in_dir "$ROOT" bash scripts/link-plan-section-refs.sh --check
  in_dir "$ROOT" bash scripts/link-plan-section-refs.sh --plan docs/plan.md docs/history/decisions.md
}

# --- dispatch --------------------------------------------------------------

if [ "$#" -eq 0 ]; then usage; fi
if [ "$1" = --list ]; then
  [ "$#" -eq 1 ] || usage
  list
  exit 0
fi

component=$1
shift
if ! all_steps=$(steps_for "$component"); then
  echo "$PROG: unknown component '$component' (one of: $COMPONENTS)" >&2
  exit 2
fi
daemon_test_args=()
scripts_suite_args=()
for ((i = 1; i <= $#; i++)); do
  if [ "${!i}" = -- ]; then
    extra_args=()
    if [ "$i" -lt "$#" ]; then
      extra_args=("${@:i+1}")
    fi
    if [ "$i" -gt 1 ]; then
      set -- "${@:1:i-1}"
    else
      set --
    fi
    case $component in
      daemon)
        if [ "$#" -ne 1 ] || [ "$1" != test ] || [ "${#extra_args[@]}" -eq 0 ]; then
          echo "$PROG: '--' must follow 'daemon test' as its only step and precede at least one go test argument" >&2
          exit 2
        fi
        daemon_test_args=("${extra_args[@]}")
        ;;
      scripts)
        if [ "${#extra_args[@]}" -eq 0 ]; then
          echo "$PROG: '--' after 'scripts' must precede at least one suite" >&2
          exit 2
        fi
        scripts_suite_args=("${extra_args[@]}")
        ;;
      *)
        echo "$PROG: '--' must follow 'daemon test' or 'scripts [step...]'" >&2
        exit 2
        ;;
    esac
    break
  fi
done
if [ "$#" -eq 0 ]; then
  # shellcheck disable=SC2086 # deliberate word split of the step list
  set -- $all_steps
fi
for step in "$@"; do
  case " $all_steps " in
    *" $step "*) ;;
    *)
      echo "$PROG: unknown step '$step' for $component (one of: $all_steps)" >&2
      exit 2
      ;;
  esac
done

if [ "$component" = daemon ]; then
  daemon_verification_settings
  # Shares compiled packages and test results across checkouts; see the
  # header. Appending keeps a caller's flags, such as a ward recipe's -p=2.
  export GOFLAGS="${GOFLAGS:+$GOFLAGS }-trimpath"
  case " $* " in
    *' test '*) daemon_test_read_partitions; daemon_test_read_heartbeat; daemon_test_read_sandbox ;;
  esac
  daemon_gocache_read_limit
  case " $* " in
    *' lint '*) use_pinned_tool golangci-lint GOLANGCI_LINT ;;
  esac
  daemon_trim_go_cache
fi
if [ "$component" = scripts ]; then
  scripts_has_suites=0
  case " $* " in
    *' suites '*) scripts_has_suites=1 ;;
  esac
  if [ "$scripts_has_suites" -eq 1 ] && [ -n "${SCRIPTS_SUITE_SHARD+x}" ]; then
    scripts_suite_read_shard
    scripts_suite_read_jobs
  fi
  if [ "${#scripts_suite_args[@]}" -gt 0 ]; then
    if [ "$scripts_has_suites" -eq 0 ]; then
      echo "$PROG: '--' for scripts requires the 'suites' step" >&2
      exit 2
    fi
    if [ -n "$scripts_suite_shard" ]; then
      echo "$PROG: SCRIPTS_SUITE_SHARD cannot be combined with '--' suite selection" >&2
      exit 2
    fi
    scripts_suite_resolve_args "${scripts_suite_args[@]}"
  fi
fi
case "$component $* " in
  scripts*' shellcheck '*) use_pinned_tool shellcheck SHELLCHECK ;;
  api*' lint '* | api*' policy '*) use_pinned_tool vacuum VACUUM ;;
esac

for step in "$@"; do
  echo "== $component $step" >&2
  "${component}_${step//-/_}"
done
if [ -n "$scripts_suite_shard" ]; then
  echo "PASS: $component ${*} (suites shard $scripts_suite_shard)"
elif [ "${#scripts_suite_selected[@]}" -gt 0 ]; then
  echo "PASS: $component ${*} -- ${scripts_suite_selected[*]}"
elif [ "${#daemon_test_args[@]}" -gt 0 ]; then
  echo "PASS: $component ${*} -- ${daemon_test_args[*]}"
else
  echo "PASS: $component ${*}"
fi
