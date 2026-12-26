#!/usr/bin/env bash
# test-swift-scratch.sh — hermetic regression suite for where the app's
# scripts put SwiftPM's build products (app/scripts/swift-scratch.sh).
#
# Lays out cordoned launches as the daemon does, under the supervised state
# root of a fixture home, and runs the shipped scripts against a recording
# stand-in for swift that writes a product where SwiftPM would and refuses
# --skip-build when that place holds no build. No Swift, Xcode, Go, or
# network.
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$SCRIPT_DIR/.." && pwd)

OWNED=$(mktemp -d)
trap 'rm -rf "${OWNED:?}"' EXIT
TMP=$(cd "${OWNED:?}" && pwd -P)

export HOME=$TMP/home GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
unset APP_MACVERIFY GIT_DIR GIT_WORK_TREE
for name in $(compgen -e); do
  case $name in FREESIDE_* | CONVERGENCE_* | EPHEMERAL_* | SWIFT_*) unset "$name" ;; esac
done

BIN=$TMP/bin
RUNS="$HOME/Library/Application Support/Freeside/cordon-runs"
mkdir -p "$BIN" "$HOME" "$RUNS" "$TMP/tmp dir"

printf '#!/bin/sh\necho Darwin\n' >"$BIN/uname"
printf '#!/bin/sh\necho 4\n' >"$BIN/sysctl"
printf '#!/bin/sh\nexit 0\n' >"$BIN/freesided"
cat >"$BIN/harness" <<'STUB'
#!/usr/bin/env bash
echo '{"api_url":"http://127.0.0.1:2","control_url":"http://127.0.0.1:3"}'
exec sleep 60
STUB
cat >"$BIN/swift" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
pkg=$PWD scratch='' skip_build='' previous=''
for arg in "$@"; do
  case $previous in
    --package-path) pkg=$arg ;;
    --scratch-path) scratch=$arg ;;
  esac
  [[ $arg != --skip-build ]] || skip_build=1
  previous=$arg
done
scratch=${scratch:-$pkg/.build}
printf '%s\t%s\n' "$scratch" "$*" >>"${SWIFT_LOG:?}"
[[ -z ${SWIFT_EXIT:-} ]] || exit "$SWIFT_EXIT"
if [[ -n $skip_build ]]; then
  for entry in workspace-state.json artifacts checkouts out/bundle; do
    [[ -e $scratch/$entry ]] || { echo "no build in $scratch: $entry" >&2; exit 1; }
  done
else
  mkdir -p "$scratch/artifacts" "$scratch/checkouts" "$scratch/out"
  echo "$pkg" >"$scratch/out/bundle"
  echo '{}' >"$scratch/workspace-state.json"
fi
IFS=, read -r -a keys <<<"${FREESIDE_SCREENSHOT_PROBE_KEYS:-}"
for key in ${keys[@]+"${keys[@]}"}; do
  echo "SCREENSHOT_RESULT $key ok"
  echo png >"$FREESIDE_SCREENSHOT_OUTPUT/$key.png"
done
echo 'Suite RealDaemonConvergenceTests passed'
echo 'Suite EphemeralDaemonClientTests passed'
echo 'Suite ScreenshotRegressionTests passed'
[[ $* != *'--filter FreesideCoreTests\.ReadyCardAccessibilityTests/'* || -n ${NO_MOVED_SUITE:-} ]] ||
  echo 'Suite ReadyCardAccessibilityTests passed'
echo 'Test insertingASurfaceUnderAnAssistiveClientDoesNotRecurse() passed'
STUB
chmod +x "$BIN"/*

pass=0
fail=0
CASE=''
OUT=''
RC=0

begin_case() {
  CASE=$1
  echo "case: $CASE"
}

check() { # <what> <command...>
  local what=$1
  shift
  if "$@"; then
    pass=$((pass + 1))
  else
    fail=$((fail + 1))
    echo "FAIL [$CASE]: $what"
    printf '%s\n' "$OUT" | sed 's/^/    | /'
  fi
}

absent() { [[ ! -e $1 && ! -L $1 ]]; }
equal() { [[ $1 == "$2" ]]; }
contains() { [[ $1 == *"$2"* ]]; }

make_checkout() { # <dir>
  local dir=$1 script
  mkdir -p "$dir/scripts" "$dir/app/scripts" "$dir/app/CommentTools" "$dir/api" \
    "$dir/app/Sources/FreesideAPI/GeneratedSources"
  for script in check.sh supervised-paths.sh run-convergence.sh run-ephemeral-client.sh; do
    cp "$ROOT/scripts/$script" "$dir/scripts/$script"
  done
  for script in render-surfaces.sh record-screenshots.sh generate-api-client.sh swift-scratch.sh; do
    cp "$ROOT/app/scripts/$script" "$dir/app/scripts/$script"
  done
  printf '#!/bin/sh\n' >"$dir/scripts/api-contract-digest.sh"
  printf '#!/bin/sh\n' >"$dir/app/scripts/write-tolerant-enums.sh"
  echo schema >"$dir/api/openapi.yaml"
  echo schema >"$dir/app/Sources/FreesideAPI/openapi.yaml"
}

make_run_without_tmp() { # <run id>; sets RUN, RUN_TMP, and TREE
  RUN=$RUNS/$1/run
  RUN_TMP=$RUN/tmp
  TREE=$RUN/worktree
  mkdir -p "$RUN/tools" "$RUN/mise-state"
  make_checkout "$TREE"
}

make_run() { # <run id>; sets RUN, RUN_TMP, and TREE
  make_run_without_tmp "$1"
  mkdir "$RUN/tmp"
}

swift_command() { # <name>; runs that shipped script in TREE
  case $1 in
    test | linux | generate | comment-tools) in_tree bash scripts/check.sh app "$1" ;;
    record) in_tree bash app/scripts/record-screenshots.sh settings-routing ;;
    render) in_tree bash app/scripts/render-surfaces.sh "$TMP/renders" routing ;;
    convergence) in_tree bash scripts/run-convergence.sh --harness "$BIN/harness" ;;
    ephemeral) in_tree bash scripts/run-ephemeral-client.sh --freesided "$BIN/freesided" ;;
  esac
}

in_tree() { # <command...>; runs it in TREE, sets OUT, RC, and LOG
  LOG=$TMP/swift.log
  : >"$LOG"
  RC=0
  OUT=$(cd "$TREE" && PATH="$BIN:$PATH" TMPDIR="$RUN_TMP" SWIFT_LOG="$LOG" "$@" 2>&1) || RC=$?
}

scratches() { cut -f 1 "$LOG" | sort -u; }
swift_runs() { wc -l <"$LOG" | tr -d ' '; }
logged() { grep -cF -- "$1" "$LOG" || true; }

convergence_test='--test-product FreesideConvergenceTests --filter FreesideConvergenceTests --skip-build'
ephemeral_test='--test-product FreesideConvergenceTests --filter EphemeralDaemonClientTests'

built_only_in() { # <scratch>; every swift command used it and the checkout stayed clean
  check "exit $RC, want 0" equal "$RC" 0
  check "swift built in: $(scratches)" equal "$(scratches)" "$1"
  check 'the scratch holds no product' test -f "$1/out/bundle"
  check 'the checkout holds app build output' absent "$TREE/app/.build"
  check 'the checkout holds CommentTools build output' absent "$TREE/app/CommentTools/.build"
}

refused_naming() { # <destination>; the script failed and swift never ran
  check "exit $RC, not a refusal" test "$RC" -ne 0
  check "the refusal does not name $1" contains "$OUT" "swift-scratch: $1"
  check 'swift ran after the refusal' equal "$(swift_runs)" 0
}

begin_case "a cordoned writer's app commands share one scratch in its own tmp"
make_run app
for step in test linux generate; do
  in_tree bash scripts/check.sh app "$step"
  built_only_in "$RUN/tmp/swift-app"
done
in_tree bash app/scripts/render-surfaces.sh "$RUN/tmp/renders" routing routing-dark
built_only_in "$RUN/tmp/swift-app"
check 'a render is missing' test -f "$RUN/tmp/renders/routing-dark-large.png"
in_tree bash app/scripts/record-screenshots.sh settings-routing
built_only_in "$RUN/tmp/swift-app"
check 'recording and verification did not both run' equal "$(swift_runs)" 2

begin_case "a cordoned writer's CommentTools build has its own scratch"
in_tree bash scripts/check.sh app comment-tools
built_only_in "$RUN/tmp/swift-comment-tools"

begin_case "the ephemeral client suite reuses the app scratch's build"
make_run ephemeral
in_tree env EPHEMERAL_FREESIDED="$BIN/freesided" bash scripts/check.sh app ephemeral
built_only_in "$RUN/tmp/swift-app"
check 'the building run does not name its one test product' \
  equal "$(logged "$ephemeral_test")" 1
in_tree env EPHEMERAL_FREESIDED="$BIN/freesided" EPHEMERAL_SKIP_BUILD=1 bash scripts/check.sh app ephemeral
built_only_in "$RUN/tmp/swift-app"
check 'the --skip-build run does not name its one test product' \
  equal "$(logged "$ephemeral_test")" 1

begin_case "convergence builds in the app scratch and its slices link that build"
make_run convergence
in_tree env CONVERGENCE_HARNESS="$BIN/harness" bash scripts/check.sh convergence run
built_only_in "$RUN/tmp/swift-app"
check 'the pass is not one build of its target and one run of its product' \
  equal "$(swift_runs):$(logged 'build --target FreesideConvergenceTests '):$(logged "$convergence_test")" 2:1:1
in_tree env CONVERGENCE_HARNESS="$BIN/harness" CONVERGENCE_ALL_TESTS=1 CONVERGENCE_SCREENSHOT_SHARDS=2 \
  bash scripts/check.sh convergence run
check "exit $RC, want 0" equal "$RC" 0
check 'the checkout holds build output' absent "$TREE/app/.build"
check 'two builds and the main run did not share the app scratch' \
  equal "$(grep -cF "$RUN/tmp/swift-app	" "$LOG")" 3
check 'the two slices did not run on their own scratch paths' \
  equal "$(grep -c '^[^	]*/shard-[01]	' "$LOG")" 2
check 'the --all-tests run did not build the libraries and then every test target' \
  equal "$(logged 'build --target FreesideCore '):$(logged 'build --build-tests '):$(logged --test-product)" 1:1:0

begin_case "a suite moved out of the main run joins the last slice alone"
make_run moved
moved_suite='FreesideCoreTests\.ReadyCardAccessibilityTests'
for shards in 1 2 3; do
  in_tree env CONVERGENCE_HARNESS="$BIN/harness" CONVERGENCE_ALL_TESTS=1 CONVERGENCE_SCREENSHOT_SHARDS=$shards \
    bash scripts/check.sh convergence run
  check "exit $RC, want 0" equal "$RC" 0
  check "with $shards slices the main run did not skip the suite once" \
    equal "$(logged "--skip $moved_suite(/|\$)"):$(grep -F "$RUN/tmp/swift-app	" "$LOG" | grep -cF -- "--skip $moved_suite(/|\$)")" 1:1
  check "with $shards slices the last one is not the only one to run the suite" \
    equal "$(logged "--filter $moved_suite/"):$(grep "/shard-$((shards - 1))	" "$LOG" | grep -cF -- "--filter $moved_suite/")" 1:1
done
in_tree env NO_MOVED_SUITE=1 CONVERGENCE_HARNESS="$BIN/harness" CONVERGENCE_ALL_TESTS=1 \
  CONVERGENCE_SCREENSHOT_SHARDS=2 bash scripts/check.sh convergence run
check "exit $RC, want 1" equal "$RC" 1
check 'the failure does not name the suite and its slice' \
  contains "$OUT" 'screenshot slice 1 did not run ReadyCardAccessibilityTests to a pass'

begin_case "concurrent runs build in their own tmp"
make_run first
first=$RUN
make_run second
second=$RUN
(cd "$first/worktree" && PATH="$BIN:$PATH" SWIFT_LOG="$TMP/first.log" bash scripts/check.sh app test) >/dev/null 2>&1 &
first_pid=$!
(cd "$second/worktree" && PATH="$BIN:$PATH" SWIFT_LOG="$TMP/second.log" bash scripts/check.sh app test) >/dev/null 2>&1 &
second_pid=$!
first_rc=0
second_rc=0
wait "$first_pid" || first_rc=$?
wait "$second_pid" || second_rc=$?
check 'a concurrent run failed' equal "$first_rc$second_rc" 00
check 'the first run built elsewhere' \
  equal "$(cat "$first/tmp/swift-app/out/bundle" 2>&1)" "$first/worktree/app"
check 'the second run built elsewhere' \
  equal "$(cat "$second/tmp/swift-app/out/bundle" 2>&1)" "$second/worktree/app"

begin_case "an existing build directory is left as it was"
make_run existing
mkdir "$TREE/app/.build"
echo mine >"$TREE/app/.build/sentinel"
in_tree bash scripts/check.sh app test
check "exit $RC, want 0" equal "$RC" 0
check 'the build directory changed' \
  equal "$(ls -A "$TREE/app/.build"):$(cat "$TREE/app/.build/sentinel")" sentinel:mine

begin_case "a failed swift command keeps its exit status"
make_run failing
in_tree env SWIFT_EXIT=7 bash scripts/check.sh app test
check "exit $RC, want 7" equal "$RC" 7
in_tree env SWIFT_EXIT=7 bash app/scripts/record-screenshots.sh settings-routing
check "exit $RC, want 7" equal "$RC" 7
check 'verification ran after a failed recording' equal "$(swift_runs)" 1

begin_case "a writer scratch that leaves the run's tmp refuses before swift runs"
make_run_without_tmp no-tmp
in_tree bash scripts/check.sh app test
refused_naming "$RUN/tmp"
make_run_without_tmp linked-tmp
mkdir "$TREE/elsewhere"
ln -s "$TREE/elsewhere" "$RUN/tmp"
in_tree bash app/scripts/render-surfaces.sh "$TMP/renders" routing
refused_naming "$RUN/tmp"
make_run linked-scratch
ln -s "$TREE/app/.build" "$RUN/tmp/swift-app"
for command in test linux generate record render convergence ephemeral; do
  swift_command "$command"
  refused_naming "$RUN/tmp/swift-app"
done
ln -s "$TREE/app/CommentTools/.build" "$RUN/tmp/swift-comment-tools"
in_tree bash scripts/check.sh app comment-tools
refused_naming "$RUN/tmp/swift-comment-tools"
make_run file-scratch
echo file >"$RUN/tmp/swift-app"
in_tree bash scripts/check.sh app test
refused_naming "$RUN/tmp/swift-app"
if [[ $(id -u) -ne 0 ]]; then
  make_run unwritable-tmp
  chmod 500 "$RUN/tmp"
  in_tree bash scripts/check.sh app test
  chmod 700 "$RUN/tmp"
  refused_naming "$RUN/tmp"
  make_run unwritable-scratch
  mkdir -m 500 "$RUN/tmp/swift-app"
  in_tree bash scripts/check.sh app test
  refused_naming "$RUN/tmp/swift-app"
fi

begin_case "an ordinary checkout keeps SwiftPM's own build directory"
RUN_TMP="$TMP/tmp dir"
for TREE in "$TMP/ordinary" "$TMP/jobs/run/worktree" "$TMP/cordon-runs/a/b/run/worktree"; do
  make_checkout "$TREE"
  in_tree bash scripts/check.sh app test linux generate
  check "exit $RC, want 0" equal "$RC" 0
  check "swift built in: $(scratches)" equal "$(scratches)" "$TREE/app/.build"
  check 'an ordinary command names a scratch path' equal "$(grep -c scratch-path "$LOG" || true)" 0
done

begin_case "APP_MACVERIFY alone turns SwiftPM's sandbox off, whatever the path"
make_run sandbox
for command in test linux generate comment-tools record render convergence ephemeral; do
  swift_command "$command"
  check "exit $RC, want 0" equal "$RC" 0
  check "$command turned the sandbox off" equal "$(grep -c -- --disable-sandbox "$LOG" || true)" 0
  APP_MACVERIFY=1 swift_command "$command"
  check "exit $RC, want 0" equal "$RC" 0
  check "$command kept the sandbox on" equal "$(grep -c -- --disable-sandbox "$LOG" || true)" "$(swift_runs)"
done

echo "test-swift-scratch.sh: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
