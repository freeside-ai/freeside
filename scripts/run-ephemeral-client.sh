#!/usr/bin/env bash
# run-ephemeral-client.sh — the headless client suite against its own
# ephemeral freesided (issue #4506).
#
# Usage: run-ephemeral-client.sh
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
# SwiftPM's --filter exits 0 when nothing matches, and a skipped suite
# exits 0 too, so the script demands the suite's own pass line before it
# counts as a pass.
#
# The build uses -trimpath, as every daemon step in check.sh does, so it
# shares their Go build cache.
#
# The script refuses a TMPDIR under a supervised daemon's state root
# (scripts/supervised-paths.sh) before mktemp creates anything there; the
# suite's daemon root sits under the same temporary directory. A test
# process that crashes can leave its loopback daemon running.
#
# Requires: Go (daemon toolchain), Swift (app toolchain), macOS.
set -euo pipefail

if (($# > 0)); then
  echo "run-ephemeral-client: unknown argument: $1" >&2
  exit 2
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
workdir="$(mktemp -d)"
cleanup() {
  rm -rf "$workdir"
}
trap cleanup EXIT

echo "building freesided" >&2
freesided="$workdir/freesided"
(cd "$repo_root/daemon" && go build -trimpath -o "$freesided" ./cmd/freesided)

test_log="$workdir/swift-test.log"
echo "running: swift test --filter EphemeralDaemonClientTests" >&2
(
  cd "$repo_root/app" &&
    FREESIDE_EPHEMERAL_FREESIDED="$freesided" \
    swift test --only-use-versions-from-resolved-file --filter EphemeralDaemonClientTests
) 2>&1 | tee "$test_log"
if ! grep -q "Suite EphemeralDaemonClientTests passed" "$test_log"; then
  echo "run-ephemeral-client: the suite did not run to a pass (zero tests matched, or the suite skipped)" >&2
  exit 1
fi
