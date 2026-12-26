#!/usr/bin/env bash
# run-convergence.sh — the §5.14 real-daemon convergence pass (issue #72).
#
# Usage: run-convergence.sh [--all-tests] [--skip-build] [--harness <path>] [--no-debug-info]
#                           [--fixed-swift-env]
#
# Builds the freeside-signet-dev harness from daemon/, launches it on
# loopback with a temporary state directory, reads the readiness line
# for the two bound URLs, and runs the FreesideConvergenceTests suite
# against it. Without those URLs in the environment the suite skips,
# so this script is the one entry point that actually exercises the
# client halves of the sixteen-test matrix against a real daemon, plus
# the cross-language enumeration that proves the Swift fixture matrix and
# the daemon's per-type action policy agree over every attention type (#204).
#
# --all-tests runs every Swift test suite, not only the convergence suite. CI
# uses it so one macOS job covers the whole Darwin-only suite
# (FreesideCoreTests, the screenshot regressions) and the convergence pass
# (#2248). It runs every suite but ScreenshotRegressionTests and the suites
# in slice_suites below in one `swift test` while the screenshot matrix
# renders as concurrent slices beside it, each slice a `swift test` with
# FREESIDE_SCREENSHOT_SHARD=<index>/<count>. Each slice also runs its share
# of the accessibility insertion pass, split by surface name (#3291), and
# slice 0 runs the suite's other tests. The last slice also runs the
# slice_suites, FreesideCoreTests suites heavy enough on the main actor to
# hold the main run back (#5053); one list drives the main run's --skip and
# that slice's --filter and pass-line check, so a suite can't leave one run
# without joining the other. Don't list a suite that skips itself without a
# window server session, since it prints no pass line there. The --skip
# pattern also names the suite itself: with only its tests skipped, the main
# run would still log a pass line for the empty suite. The matrix and
# the pass run serially on the main actor, so one process left two of the
# runner's three cores idle for most of the job (#2292). Each slice runs on
# its own `--scratch-path`, because SwiftPM holds the scratch path's lock for
# a whole `swift test` run, so concurrent runs on one scratch path would run
# one after another. A slice's scratch path holds a copy of app/.build's
# workspace-state.json and symlinks to its artifacts, checkouts, and out: a
# `swift test --skip-build` run reads those and writes only its own lock and
# markers at the top of the scratch path. In a cordoned run's worktree the
# build, the main run, and those links use app/scripts/swift-scratch.sh's
# path in place of app/.build.
# CONVERGENCE_SCREENSHOT_SHARDS sets the slice count: default the smaller of
# the core count and 2, because on the three-core runner two slices beat
# three, whose extra process slowed the other suites more than it sped the
# matrix (#2292); 1 runs the suite whole in one process.
# CONVERGENCE_TEST_TIMEOUT bounds the concurrent test phase in seconds
# (from when the runs start, default 1200): if any run is still
# alive past the deadline, the script prints the stalled runs, their live
# process tree, and every run's log, stops those processes, and exits 1.
# Ending itself guarantees the logs print even when an external cancel
# signal would never let the EXIT trap finish (#3311).
#
# Both paths build first, then run every `swift test` with --skip-build.
# Without --all-tests, one `swift build --target FreesideConvergenceTests`
# builds only the bundle this pass and run-ephemeral-client.sh run, so no
# other test target compiles (#5053). That leaves the other targets' bundles
# missing, and `swift test --skip-build` fails on a missing bundle whatever
# its --filter selects, so the run also passes
# `--test-product FreesideConvergenceTests`. The flag is hidden from
# SwiftPM's help; a toolchain that drops it fails the run.
#
# With --all-tests the build takes two `swift build` steps with the same
# flags. The first step, `--target FreesideCore`, builds the library targets;
# the second, `--build-tests`, builds only the test targets. Asked to rebuild
# libraries and test targets in one invocation, Swift Build runs them one
# product after another, while the library step schedules the libraries side
# by side; on a restored build whose generated API client changed, the two
# steps took about 25 s against 34 s locally, with byte-identical outputs
# (#4348).
#
# --skip-build runs the test bundle already in app/.build instead of
# building one. CI sets it only on an exact hit of the Swift build cache,
# whose key hashes all of app/, so the bundle was built from this tree
# (#2291).
#
# --harness <path> launches that freeside-signet-dev binary instead of
# building one, and refuses a path that is not an executable file. CI
# passes it only on an exact hit of the convergence harness cache, whose
# key names daemon/'s git tree, so the binary was built from this tree
# with the build command below (#3293). Without it the harness is built
# here.
#
# The harness builds with -trimpath, as every daemon step in check.sh
# does. Go hashes the flag and each package's directory into its build
# cache keys, so without it the harness reuses none of the build cache
# CI restores from daemon-ci.yml's `macos-main` job, which compiles with
# -trimpath. The flag changes only the file paths a stack trace prints,
# and those modernc.org's libc and sqlite print in their crash and debug
# messages, which read runtime.Caller; nothing else in the harness graph
# reads a source path (#3293).
#
# --no-debug-info adds `-debug-info-format none` to every swift command, so
# the test bundle is built without DWARF: about 7% less build CPU in
# #3292's measurement. Assertion failures keep their source locations,
# which Swift Testing records through macros; crash backtraces lose line
# numbers. Only CI sets it (CONVERGENCE_NO_DEBUG_INFO), and app-ci.yml's
# cached build carries the same flag, so --skip-build on a restored bundle
# runs one built as this script would build it. Local runs leave it off:
# SwiftPM rebuilds app/.build whenever the flags change, so they keep
# sharing it with plain `swift build` and `swift test`.
#
# --fixed-swift-env runs every `swift build`, on both paths, through
# scripts/swift-fixed-env.sh, so its environment matches the one
# app-ci.yml's cached build ran in, and SwiftPM reuses the manifest cache
# the restored build carries. The `swift test` runs keep the caller's
# environment: each carries per-run variables the tests read, such as the
# convergence URLs, and SwiftPM keys its manifest cache on every variable,
# so they could not match the cached build's environment anyway. Only CI
# sets it (CONVERGENCE_FIXED_SWIFT_ENV).
#
# In a slot of the macOS verification executor (#3155) the sandbox admits
# only the slot's reserved ports, which the room passes as
# FREESIDE_VERIFY_PORTS, comma-separated. When it is set, the harness
# listens on the first two (API and control) and its ntfy URL names the
# third, where nothing answers, as nothing answers port 1 otherwise.
# APP_MACVERIFY non-empty adds --disable-sandbox to every swift command,
# since SwiftPM's sandbox does not nest inside the room's. With neither set,
# the script runs exactly as CI runs it.
#
# The script refuses a TMPDIR under a supervised daemon's state root
# (scripts/supervised-paths.sh) before mktemp creates anything there, unless
# it is the checkout's own cordon run run/tmp, where a cordoned check runs it.
#
# Requires: Go (daemon toolchain, unless --harness), Swift (app toolchain),
# macOS.
set -euo pipefail

all_tests=""
skip_build=""
harness=""
debug_info_args=()
fixed_swift_env=""
while (($# > 0)); do
  case "$1" in
    --all-tests) all_tests=1 ;;
    --skip-build) skip_build=1 ;;
    --no-debug-info) debug_info_args=(-debug-info-format none) ;;
    --fixed-swift-env) fixed_swift_env=1 ;;
    --harness)
      if (($# < 2)); then
        echo "run-convergence: --harness needs a path" >&2
        exit 2
      fi
      harness="$2"
      shift
      ;;
    *)
      echo "run-convergence: unknown argument: $1" >&2
      exit 2
      ;;
  esac
  shift
done
if [[ -n "$harness" && ! (-f "$harness" && -x "$harness") ]]; then
  echo "run-convergence: --harness is not an executable file: $harness" >&2
  exit 2
fi
# A path without a slash would launch from PATH, not the file checked here.
if [[ -n "$harness" && "$harness" != /* ]]; then
  harness="$PWD/$harness"
fi

# The convergence target exists only on Darwin (app/Package.swift), and
# SwiftPM's --filter exits 0 when nothing matches, so off macOS this
# script would report success having run zero tests.
if [[ "$(uname)" != "Darwin" ]]; then
  echo "run-convergence: requires macOS (FreesideConvergenceTests is Darwin-only)" >&2
  exit 1
fi

shards=""
test_timeout=""
if [[ -n "$all_tests" ]]; then
  cores="$(sysctl -n hw.ncpu)"
  shards="${CONVERGENCE_SCREENSHOT_SHARDS:-$((cores < 2 ? cores : 2))}"
  if [[ ! "$shards" =~ ^[1-9][0-9]*$ ]]; then
    echo "run-convergence: CONVERGENCE_SCREENSHOT_SHARDS must be a positive integer, got: $shards" >&2
    exit 2
  fi
  test_timeout="${CONVERGENCE_TEST_TIMEOUT:-1200}"
  if [[ ! "$test_timeout" =~ ^[1-9][0-9]*$ ]]; then
    echo "run-convergence: CONVERGENCE_TEST_TIMEOUT must be a positive integer, got: $test_timeout" >&2
    exit 2
  fi
fi

listen_addr="127.0.0.1:0"
control_addr="127.0.0.1:0"
ntfy_url="http://127.0.0.1:1"
if [[ -n "${FREESIDE_VERIFY_PORTS:-}" ]]; then
  IFS=, read -r -a verify_ports <<<"$FREESIDE_VERIFY_PORTS"
  if ((${#verify_ports[@]} < 3)); then
    echo "run-convergence: FREESIDE_VERIFY_PORTS needs at least three ports, got: $FREESIDE_VERIFY_PORTS" >&2
    exit 2
  fi
  for port in "${verify_ports[@]}"; do
    if [[ ! "$port" =~ ^[1-9][0-9]{0,4}$ ]] || ((port > 65535)); then
      echo "run-convergence: FREESIDE_VERIFY_PORTS holds a malformed port: $FREESIDE_VERIFY_PORTS" >&2
      exit 2
    fi
  done
  listen_addr="127.0.0.1:${verify_ports[0]}"
  control_addr="127.0.0.1:${verify_ports[1]}"
  ntfy_url="http://127.0.0.1:${verify_ports[2]}"
fi
sandbox_args=()
if [[ -n "${APP_MACVERIFY:-}" ]]; then
  sandbox_args=(--disable-sandbox)
fi

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/supervised-paths.sh
source "$repo_root/scripts/supervised-paths.sh"
refuse_supervised_path "run-convergence TMPDIR" "${TMPDIR:-/tmp}" "$repo_root" || exit 2
# shellcheck source=app/scripts/swift-scratch.sh
source "$repo_root/app/scripts/swift-scratch.sh"
app_scratch="$(swift_scratch_path "$repo_root" app)"
app_scratch_args=(${app_scratch:+--scratch-path "$app_scratch"})
workdir="$(mktemp -d)"
harness_pid=""
# The --all-tests runs, which write to logs under $workdir. Cleanup prints
# the logs if the script ends before it has, so a cancelled or timed-out
# run still shows its output.
run_pids=()
run_logs=()
logs_printed=""

print_logs() {
  logs_printed=1
  local log
  for log in "${run_logs[@]}"; do
    echo "==> ${log##*/} <=="
    cat "$log"
    # A run killed mid-line leaves no final newline.
    if [[ -n "$(tail -c 1 "$log")" ]]; then
      echo
    fi
  done
}

# Collect every descendant PID recursively so timeout diagnostics and
# termination cover grandchildren such as swiftpm-testing-helper, not
# just the subshell's direct child.
descendants() {
  local children child
  children="$(pgrep -P "$1" 2>/dev/null || true)"
  while IFS= read -r child; do
    [[ -n "$child" ]] || continue
    echo "$child"
    descendants "$child"
  done <<<"$children"
}

# Poll until every listed PID has exited or tenths*0.1s have elapsed.
wait_gone() {
  local tenths="$1"
  shift
  local i pid alive
  for ((i = 0; i < tenths; i++)); do
    alive=""
    for pid in "$@"; do
      if kill -0 "$pid" 2>/dev/null; then
        alive=1
        break
      fi
    done
    if [[ -z "$alive" ]]; then
      return 0
    fi
    sleep 0.1
  done
  return 1
}

# Report stalled --all-tests runs, print every log, stop their process
# trees, and exit 1.
abort_stalled_runs() {
  echo "$(date +%T) run-convergence: test runs still going after ${test_timeout}s: ${alive_names[*]}" >&2
  local pid desc child ps_pids
  local tree_pids=()
  local survivors=()
  for pid in "${alive_pids[@]}"; do
    tree_pids+=("$pid")
    desc="$(descendants "$pid")"
    while IFS= read -r child; do
      [[ -n "$child" ]] || continue
      tree_pids+=("$child")
    done <<<"$desc"
  done
  ps_pids="$(IFS=,; echo "${tree_pids[*]}")"
  ps -ww -o pid=,ppid=,etime=,command= -p "$ps_pids" >&2 || true
  print_logs
  # Re-list descendants right before signalling: a slow run that was still
  # making progress can spawn a new child (for example a second
  # swiftpm-testing-helper) while print_logs is dumping the logs.
  for pid in "${alive_pids[@]}"; do
    desc="$(descendants "$pid")"
    while IFS= read -r child; do
      [[ -n "$child" ]] || continue
      tree_pids+=("$child")
    done <<<"$desc"
  done
  # Suppress stderr while stopping and reaping so bash's background-job
  # termination notices do not land under the last printed log section.
  {
    kill -TERM "${tree_pids[@]}" || true
    wait_gone 100 "${tree_pids[@]}" || true
    for pid in "${tree_pids[@]}"; do
      if kill -0 "$pid"; then
        survivors+=("$pid")
      fi
    done
    if ((${#survivors[@]} > 0)); then
      kill -KILL "${survivors[@]}" || true
    fi
    for pid in "${run_pids[@]}"; do
      wait "$pid" || true
    done
    if ((${#survivors[@]} > 0)); then
      wait_gone 10 "${survivors[@]}" || true
    fi
  } 2>/dev/null
  run_pids=()
  exit 1
}

cleanup() {
  # Print logs before stopping runs so a cancel or early failure that
  # reaches this trap dumps buffered output even if stopping blocks.
  if [[ -z "$logs_printed" ]] && ((${#run_logs[@]} > 0)); then
    print_logs
  fi
  if ((${#run_pids[@]} > 0)); then
    local pid
    for pid in "${run_pids[@]}"; do
      pkill -P "$pid" 2>/dev/null || true
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    done
  fi
  if [[ -n "$harness_pid" ]] && kill -0 "$harness_pid" 2>/dev/null; then
    kill "$harness_pid" 2>/dev/null || true
    wait "$harness_pid" 2>/dev/null || true
  fi
  rm -rf "$workdir"
}
trap cleanup EXIT

if [[ -n "$harness" ]]; then
  echo "using prebuilt freeside-signet-dev: $harness" >&2
else
  echo "building freeside-signet-dev" >&2
  harness="$workdir/freeside-signet-dev"
  (cd "$repo_root/daemon" && go build -trimpath -o "$harness" ./cmd/freeside-signet-dev)
fi

# Pairing now grants a usable ntfy subscription. The convergence matrix does
# not publish notifications, so a valid loopback sink is enough to compose
# the same required contract without introducing network access.
"$harness" -db "$workdir/signet.db" -listen "$listen_addr" -control "$control_addr" \
  -ntfy-url "$ntfy_url" > "$workdir/readiness.json" &
harness_pid=$!

# The harness prints one JSON readiness line on stdout once both
# listeners are bound; give it a bounded window. Wait for the trailing
# newline, not just first bytes, so a partially flushed line never
# reaches the extraction below.
ready=""
for _ in $(seq 1 50); do
  if [[ -s "$workdir/readiness.json" ]] && grep -q '}' "$workdir/readiness.json"; then
    ready=1
    break
  fi
  if ! kill -0 "$harness_pid" 2>/dev/null; then
    echo "run-convergence: harness exited before readiness" >&2
    exit 1
  fi
  sleep 0.1
done
if [[ -z "$ready" ]]; then
  echo "run-convergence: no readiness line within 5s" >&2
  exit 1
fi

api_url="$(sed -n 's/.*"api_url":"\([^"]*\)".*/\1/p' "$workdir/readiness.json")"
control_url="$(sed -n 's/.*"control_url":"\([^"]*\)".*/\1/p' "$workdir/readiness.json")"
if [[ -z "$api_url" || -z "$control_url" ]]; then
  echo "run-convergence: malformed readiness line: $(cat "$workdir/readiness.json")" >&2
  exit 1
fi
echo "harness ready: api=$api_url control=$control_url" >&2

# A filter that matches nothing, or a suite that skips (env not seen),
# still exits 0, so demand positive evidence that the suite ran and
# passed before this command counts as a convergence pass. The same
# evidence is demanded of an --all-tests run, where the suite is one of
# many. The command line goes to stderr so a CI log shows whether the
# build was skipped.
swift_args=(--only-use-versions-from-resolved-file ${sandbox_args[@]+"${sandbox_args[@]}"} ${debug_info_args[@]+"${debug_info_args[@]}"})
if [[ -z "$all_tests" ]]; then
  swift_args+=(--test-product FreesideConvergenceTests --filter FreesideConvergenceTests)
fi
if [[ -z "$skip_build" ]]; then
  build_env=()
  if [[ -n "$fixed_swift_env" ]]; then
    build_env=(bash "$repo_root/scripts/swift-fixed-env.sh")
  fi
  swift_build() {
    echo "running: swift build $*" >&2
    (
      cd "$repo_root/app" &&
        ${build_env[@]+"${build_env[@]}"} swift build "$@"
    ) 2>&1 | tee -a "$workdir/swift-build.log"
  }
  library_args=(--target FreesideCore --only-use-versions-from-resolved-file ${sandbox_args[@]+"${sandbox_args[@]}"} ${debug_info_args[@]+"${debug_info_args[@]}"})
  build_args=(--build-tests --only-use-versions-from-resolved-file ${sandbox_args[@]+"${sandbox_args[@]}"} ${debug_info_args[@]+"${debug_info_args[@]}"})
  convergence_build_args=(--target FreesideConvergenceTests --only-use-versions-from-resolved-file ${sandbox_args[@]+"${sandbox_args[@]}"} ${debug_info_args[@]+"${debug_info_args[@]}"})
  library_args+=(${app_scratch_args[@]+"${app_scratch_args[@]}"})
  build_args+=(${app_scratch_args[@]+"${app_scratch_args[@]}"})
  convergence_build_args+=(${app_scratch_args[@]+"${app_scratch_args[@]}"})
  if [[ -n "$all_tests" ]]; then
    swift_build "${library_args[@]}"
    swift_build "${build_args[@]}"
  else
    swift_build "${convergence_build_args[@]}"
  fi
fi
swift_args+=(--skip-build)
convergence_args=("${swift_args[@]}" ${app_scratch_args[@]+"${app_scratch_args[@]}"})
if [[ -z "$all_tests" ]]; then
  echo "running: swift test ${convergence_args[*]}" >&2
  test_log="$workdir/swift-test.log"
  (
    cd "$repo_root/app" &&
      FREESIDE_CONVERGENCE_URL="$api_url" \
      FREESIDE_CONVERGENCE_CONTROL_URL="$control_url" \
      swift test "${convergence_args[@]}"
  ) 2>&1 | tee "$test_log"
  if ! grep -q "Suite RealDaemonConvergenceTests passed" "$test_log"; then
    echo "run-convergence: the convergence suite did not run to a pass (zero tests matched, or the suite skipped)" >&2
    exit 1
  fi
  exit 0
fi

slice_suites=(${SLICE_SUITES:-})
slice_suite_skips=()
slice_suite_filters=()
for suite in ${slice_suites[@]+"${slice_suites[@]}"}; do
  slice_suite_skips+=(--skip "FreesideCoreTests\.$suite(/|\$)")
  slice_suite_filters+=(--filter "FreesideCoreTests\.$suite/")
done
main_args=("${convergence_args[@]}" --skip ScreenshotRegressionTests ${slice_suite_skips[@]+"${slice_suite_skips[@]}"})

built="${app_scratch:-$repo_root/app/.build}"
link_start=$SECONDS
for ((i = 0; i < shards; i++)); do
  scratch="$workdir/shard-$i"
  mkdir "$scratch"
  cp "$built/workspace-state.json" "$scratch/"
  for entry in artifacts checkouts out; do
    ln -s "$built/$entry" "$scratch/$entry"
  done
done
echo "linked ${app_scratch:-app/.build} into $shards slice scratch paths in $((SECONDS - link_start))s" >&2

# Redirected to a file, the test process's stdout is block-buffered, so a
# stopped run would lose its unflushed tail (including the hung test's
# `started` line); CoreFoundation reads NSUnbufferedIO=YES at startup and
# unbuffers it.
echo "$(date +%T) starting: swift test ${main_args[*]}" >&2
(
  cd "$repo_root/app" &&
    NSUnbufferedIO=YES \
    FREESIDE_CONVERGENCE_URL="$api_url" \
    FREESIDE_CONVERGENCE_CONTROL_URL="$control_url" \
    swift test "${main_args[@]}"
) >"$workdir/main.log" 2>&1 &
run_pids+=($!)
run_logs+=("$workdir/main.log")
for ((i = 0; i < shards; i++)); do
  # Slice 0 runs the whole suite, so its other tests run once; the rest
  # run only their shares of the matrix and of the insertion pass.
  filters=(
    --filter ScreenshotRegressionTests/surfacesMatchRecordedPixels
    --filter ScreenshotRegressionTests/insertingASurfaceUnderAnAssistiveClientDoesNotRecurse
  )
  if ((i == 0)); then
    filters=(--filter ScreenshotRegressionTests)
  fi
  if ((i == shards - 1)); then
    filters+=(${slice_suite_filters[@]+"${slice_suite_filters[@]}"})
  fi
  shard_args=("${swift_args[@]}" --scratch-path "$workdir/shard-$i" "${filters[@]}")
  selector=""
  if ((shards > 1)); then
    selector="$i/$shards"
  fi
  echo "$(date +%T) starting: ${selector:+FREESIDE_SCREENSHOT_SHARD=$selector }swift test ${shard_args[*]}" >&2
  (
    cd "$repo_root/app"
    unset FREESIDE_SCREENSHOT_SHARD
    if [[ -n "$selector" ]]; then
      export FREESIDE_SCREENSHOT_SHARD="$selector"
    fi
    NSUnbufferedIO=YES swift test "${shard_args[@]}"
  ) >"$workdir/shard-$i.log" 2>&1 &
  run_pids+=($!)
  run_logs+=("$workdir/shard-$i.log")
done

# Poll until every run finishes or the test phase outlives its deadline,
# so a hung swift test ends here with process diagnostics and every log
# instead of waiting on an external cancel that may never reach cleanup.
deadline=$((SECONDS + test_timeout))
while true; do
  alive_pids=()
  alive_names=()
  for index in "${!run_pids[@]}"; do
    if kill -0 "${run_pids[$index]}" 2>/dev/null; then
      alive_pids+=("${run_pids[$index]}")
      alive_names+=("${run_logs[$index]##*/}")
    fi
  done
  if ((${#alive_pids[@]} == 0)); then
    break
  fi
  if ((SECONDS >= deadline)); then
    abort_stalled_runs
  fi
  sleep 0.2
done

# Wait for every run before printing, so one failure doesn't cut the
# other logs short, then print the logs one after another.
failed=()
for index in "${!run_pids[@]}"; do
  if ! wait "${run_pids[$index]}"; then
    failed+=("${run_logs[$index]##*/}")
  fi
done
run_pids=()
echo "$(date +%T) all runs finished" >&2
print_logs

if ((${#failed[@]} > 0)); then
  echo "run-convergence: swift test failed in ${failed[*]}; see the logs above" >&2
  exit 1
fi
# A filter that matches nothing still passes, so every run must show its
# suite's pass line.
if ! grep -q "Suite RealDaemonConvergenceTests passed" "$workdir/main.log"; then
  echo "run-convergence: the convergence suite did not run to a pass (zero tests matched, or the suite skipped)" >&2
  exit 1
fi
for ((i = 0; i < shards; i++)); do
  if ! grep -q "Suite ScreenshotRegressionTests passed" "$workdir/shard-$i.log"; then
    echo "run-convergence: screenshot slice $i did not run to a pass" >&2
    exit 1
  fi
  # The suite's pass line holds when a filter drops the insertion pass, so
  # each slice must also show the pass's own line (#3291).
  if ! grep -qF "Test insertingASurfaceUnderAnAssistiveClientDoesNotRecurse() passed" "$workdir/shard-$i.log"; then
    echo "run-convergence: screenshot slice $i did not run its insertion pass to a pass" >&2
    exit 1
  fi
done
for suite in ${slice_suites[@]+"${slice_suites[@]}"}; do
  if ! grep -q "Suite $suite passed" "$workdir/shard-$((shards - 1)).log"; then
    echo "run-convergence: screenshot slice $((shards - 1)) did not run $suite to a pass" >&2
    exit 1
  fi
done
