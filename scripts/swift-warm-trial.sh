#!/usr/bin/env bash
# Trial only, on a draft PR that never merges: measure an app PR's restored
# Swift build on CI per footprint, built as the convergence job builds it:
# Spotlight off, the xcrun lookups started early, the restore hook, and
# swift run through scripts/swift-fixed-env.sh.
set -uo pipefail

out="${RUNNER_TEMP:?}/trial"
mkdir -p "$out"
flags=(--only-use-versions-from-resolved-file --build-tests -debug-info-format none)
manifests="$HOME/Library/Caches/org.swift.swiftpm/manifests"
pristine="$RUNNER_TEMP/pristine-build"
failed=0

now() { python3 -c 'import time; print(f"{time.time():.3f}")'; }
elapsed() { python3 -c "print(f'{$2 - $1:.2f}')"; }
stamp() {
  python3 -u -c '
import sys, time
t0 = time.time()
for line in sys.stdin:
    t = time.time()
    sys.stdout.write(f"{t:.2f} +{t - t0:7.2f} {line}")
'
}

build() {
  local name=$1 start end rc first
  start=$(now)
  (cd app && bash ../scripts/swift-fixed-env.sh swift build "${flags[@]}") 2>&1 | stamp >"$out/$name.log"
  rc=${PIPESTATUS[0]}
  end=$(now)
  first=$(grep -m1 -E 'Building for|Compiling|Planning' "$out/$name.log" | sed -E 's/^[^ ]+ \+ *([0-9.]+) .*/\1/')
  [ "$rc" -eq 0 ] || failed=1
  BUILD_SECONDS=$(elapsed "$start" "$end")
  BUILD_RC=$rc
  BUILD_FIRST=${first:-none}
}

case "${1:-}" in
  sampler)
    while :; do
      echo "=== $(now) load $(sysctl -n vm.loadavg)"
      ps -Ao pcpu,pid,comm -r | head -7 | cut -c1-140
      ps -Ao pid,ppid,etime,args | grep -E '[x]codebuild|[s]imctl|[c]lang-stat-cache|[x]crun' | cut -c1-400
      sleep 0.5
    done >"$out/ps.log" 2>&1 &
    disown
    ;;
  save)
    sysctl -n hw.ncpu hw.memsize machdep.cpu.brand_string
    build cold
    echo "TRIAL cold: rc=$BUILD_RC wall=$BUILD_SECONDS s, first build line at $BUILD_FIRST"
    tail -n 3 "$out/cold.log"
    [ "$BUILD_RC" -eq 0 ] || exit 1
    start=$(now)
    bash scripts/swift-build-warm.sh save app
    echo "TRIAL save hook: $(elapsed "$start" "$(now)") s"
    echo "TRIAL build size: $(du -sk app/.build | awk '{print $1}') KiB"
    echo "TRIAL manifest cache: $(du -sk app/.build/swiftpm-manifests | awk '{print $1}') KiB"
    ;;
  pr)
    [ -d app/.build ] || { echo "no restored app/.build" >&2; exit 1; }
    echo "TRIAL restored size: $(du -sk app/.build | awk '{print $1}') KiB"
    mv app/.build "$pristine"
    printf 'case\tmerges\thook_s\tbuild_s\tfirst_line_s\trc\n' >"$out/summary.tsv"
    index=0
    while IFS=$'\t' read -r name merges; do
      index=$((index + 1))
      git apply --binary "trial/patches/$name.patch" || { echo "patch $name did not apply" >&2; exit 1; }
      cp -c -R -p "$pristine" app/.build
      rm -rf "$manifests"
      start=$(now)
      status=0
      bash scripts/swift-build-warm.sh restore app || status=$?
      hook=$(elapsed "$start" "$(now)")
      [ "$status" -eq 0 ] || { echo "restore hook exited $status on $name" >&2; exit 1; }
      build "$(printf '%02d' "$index")-$name"
      printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$name" "$merges" "$hook" "$BUILD_SECONDS" \
        "$BUILD_FIRST" "$BUILD_RC" | tee -a "$out/summary.tsv"
      rm -rf app/.build
      git checkout -q -- . && git clean -qfd -- app api
    done <trial/cases.tsv
    exit "$failed"
    ;;
  report)
    column -t -s $'\t' "$out/summary.tsv" 2>/dev/null || true
    cat "$RUNNER_TEMP/xcrun-lookups.log" 2>/dev/null || true
    for f in "$out"/*.log; do
      [ "$(basename "$f")" = ps.log ] && continue
      echo "--- $(basename "$f") (head and tail)"
      head -n 4 "$f" | cut -c1-200
      tail -n 2 "$f" | cut -c1-200
    done
    ;;
  *)
    echo "usage: swift-warm-trial.sh sampler|save|pr|report" >&2
    exit 2
    ;;
esac
