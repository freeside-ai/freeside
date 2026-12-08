#!/usr/bin/env bash
# Diagnostic only, never merge: time where a CI job's first swift build
# spends the seconds before SwiftPM's own build clock starts.
set -uo pipefail

out="${RUNNER_TEMP:?}/diag"
mkdir -p "$out"
flags=(--only-use-versions-from-resolved-file --build-tests -debug-info-format none)

now() { python3 -c 'import time; print(f"{time.time():.2f}")'; }
stamp() {
  python3 -u -c '
import sys, time
t0 = time.time()
for line in sys.stdin:
    t = time.time()
    sys.stdout.write(f"{t:.2f} +{t - t0:7.2f} {line}")
'
}
timed() {
  local name=$1 start end rc
  shift
  start=$(now)
  "$@" 2>&1 | stamp >"$out/$name.log"
  rc=${PIPESTATUS[0]}
  end=$(now)
  local building complete
  building=$(grep -m1 -E 'Building for|Compiling|Planning' "$out/$name.log" | awk '{print $2}')
  complete=$(grep -m1 'Build complete' "$out/$name.log" | sed 's/^[^ ]* *[^ ]* //')
  echo "DIAG $name: rc=$rc wall=$(python3 -c "print(f'{$end - $start:.1f}')") s, first build line at ${building:-none}, ${complete:-no build line}"
}

tiny() {
  local dir="$RUNNER_TEMP/$1"
  mkdir -p "$dir/Sources/Tiny"
  cat >"$dir/Package.swift" <<'SWIFT'
// swift-tools-version:6.0
import PackageDescription
let package = Package(name: "Tiny", targets: [.target(name: "Tiny")])
SWIFT
  echo 'public let tiny = 1' >"$dir/Sources/Tiny/Tiny.swift"
  (cd "$dir" && swift build -v)
}

manifests="$HOME/Library/Caches/org.swift.swiftpm/manifests"

case "${1:-}" in
  sampler)
    while :; do
      echo "=== $(now) load $(sysctl -n vm.loadavg)"
      ps -Ao pcpu,pid,comm -r | head -7 | cut -c1-140
      sleep 1
    done >"$out/ps.log" 2>&1 &
    disown
    ;;
  early)
    sysctl -n hw.ncpu hw.memsize machdep.cpu.brand_string
    sw_vers
    echo "manifest cache before anything: $(ls "$manifests" 2>&1 | tr '\n' ' ')"
    timed swift-version-1 swift --version
    timed swift-version-2 swift --version
    timed swift-build-version-1 swift build --version
    timed swift-build-version-2 swift build --version
    timed tiny-1 tiny tiny1
    timed tiny-2 tiny tiny2
    ;;
  app)
    cd app || exit 1
    echo "manifest cache before the app: $(du -sh "$manifests" 2>&1)"
    timed describe-1 swift package --only-use-versions-from-resolved-file -v describe --type json
    timed describe-2 swift package --only-use-versions-from-resolved-file -v describe --type json
    echo "manifest cache after describe: $(du -sh "$manifests" 2>&1)"
    timed build-1 swift build "${flags[@]}" -v
    timed build-2 swift build "${flags[@]}" -v
    rm -rf "$manifests"
    timed build-3-no-manifest-cache swift build "${flags[@]}" -v
    timed build-4 swift build "${flags[@]}" -v
    timed cold-scratch swift build "${flags[@]}" --scratch-path "$RUNNER_TEMP/cold"
    rm -rf "$RUNNER_TEMP/cold"
    ;;
  report)
    for f in "$out"/*.log; do
      [ "$(basename "$f")" = ps.log ] && continue
      echo "--- $(basename "$f") (first 25 lines)"
      head -n 25 "$f" | cut -c1-220
    done
    ;;
  *)
    echo "usage: swift-warm-diag.sh sampler|early|app|report" >&2
    exit 2
    ;;
esac
