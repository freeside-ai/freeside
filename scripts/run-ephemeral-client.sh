#!/usr/bin/env bash
# run-ephemeral-client.sh — the headless client suite against its own
# ephemeral freesided (issue #4506).
#
# Usage: run-ephemeral-client.sh [--freesided <path>] [--skip-build]
#
# Builds freesided from daemon/ into a temporary work directory and runs
# the EphemeralDaemonClientTests suite with FREESIDE_EPHEMERAL_FREESIDED
# naming it. The suite launches that binary itself, on loopback port 0
# with `-driver scenario -scenario live-writer` in a temporary root it
# creates and removes, pairs through the client models, restarts the
# daemon before approving the specification, reads the writer's live
# transcript, and steers it. Without the variable the suite skips, so plain
# `swift test` and run-convergence.sh need no daemon.
#
# --freesided <path> launches that freesided binary instead of building one,
# and refuses a path that is not an executable file. CI passes it only on an
# exact hit of the convergence harness cache, whose key names daemon/'s git
# tree, so the binary was built from this tree with the build command below.
# Without it, freesided is built here.
#
# --skip-build adds --skip-build to swift test so it runs the test bundle
# already in app/.build, or in a cordoned run's scratch
# (app/scripts/swift-scratch.sh), instead of compiling Swift. CI sets it right
# after the convergence pass has built or restored that bundle.
#
# Every run passes `--test-product FreesideConvergenceTests`, the one bundle
# that holds the suite. With --skip-build that lets the suite run after a
# convergence pass that built no other test target, and without it only that
# bundle is built (#5053).
#
# APP_MACVERIFY non-empty adds --disable-sandbox to swift test, since
# SwiftPM's sandbox does not nest inside another. The suite still can't pass
# in a cordoned run, whose rules deny the pairing socket directory its daemon
# creates in /tmp.
#
# SwiftPM's --filter exits 0 when nothing matches, and a skipped suite
# exits 0 too, so the script demands the suite's own pass line before it
# counts as a pass.
#
# The build uses -trimpath, as every daemon step in check.sh does, so it
# shares their Go build cache.
#
# The script refuses a TMPDIR under a supervised daemon's state root
# (scripts/supervised-paths.sh) before mktemp creates anything there, unless
# it is the checkout's own cordon run run/tmp; the suite's daemon root sits
# under the same temporary directory. A test process that crashes can leave
# its loopback daemon running.
#
# Requires: Go (daemon toolchain, unless --freesided), Swift (app toolchain),
# macOS.
set -euo pipefail

freesided=""
skip_build=""
while (($# > 0)); do
  case "$1" in
    --skip-build) skip_build=1 ;;
    --freesided)
      if (($# < 2)) || [[ -z "$2" ]]; then
        echo "run-ephemeral-client: --freesided needs a path" >&2
        exit 2
      fi
      freesided="$2"
      shift
      ;;
    *)
      echo "run-ephemeral-client: unknown argument: $1" >&2
      exit 2
      ;;
  esac
  shift
done
if [[ -n "$freesided" && ! (-f "$freesided" && -x "$freesided") ]]; then
  echo "run-ephemeral-client: --freesided is not an executable file: $freesided" >&2
  exit 2
fi
if [[ -n "$freesided" && "$freesided" != /* ]]; then
  freesided="$PWD/$freesided"
fi

# The suite's target exists only on Darwin (app/Package.swift).
if [[ "$(uname)" != "Darwin" ]]; then
  echo "run-ephemeral-client: requires macOS (FreesideConvergenceTests is Darwin-only)" >&2
  exit 1
fi

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/supervised-paths.sh
source "$repo_root/scripts/supervised-paths.sh"
refuse_supervised_path "run-ephemeral-client TMPDIR" "${TMPDIR:-/tmp}" "$repo_root" || exit 2
# shellcheck source=app/scripts/swift-scratch.sh
source "$repo_root/app/scripts/swift-scratch.sh"
app_scratch="$(swift_scratch_path "$repo_root" app)"
workdir="$(mktemp -d)"
cleanup() {
  rm -rf "$workdir"
}
trap cleanup EXIT

if [[ -n "$freesided" ]]; then
  echo "using prebuilt freesided: $freesided" >&2
else
  echo "building freesided" >&2
  freesided="$workdir/freesided"
  (cd "$repo_root/daemon" && go build -trimpath -o "$freesided" ./cmd/freesided)
fi

swift_args=(--only-use-versions-from-resolved-file)
if [[ -n "$skip_build" ]]; then
  swift_args+=(--skip-build)
fi
swift_args+=(--test-product FreesideConvergenceTests --filter EphemeralDaemonClientTests)
swift_args+=(${APP_MACVERIFY:+--disable-sandbox} ${app_scratch:+--scratch-path "$app_scratch"})

test_log="$workdir/swift-test.log"
echo "running: swift test ${swift_args[*]}" >&2
(
  cd "$repo_root/app" &&
    FREESIDE_EPHEMERAL_FREESIDED="$freesided" \
    swift test "${swift_args[@]}"
) 2>&1 | tee "$test_log"
if ! grep -q "Suite EphemeralDaemonClientTests passed" "$test_log"; then
  echo "run-ephemeral-client: the suite did not run to a pass (zero tests matched, or the suite skipped)" >&2
  exit 1
fi
