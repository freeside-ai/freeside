#!/usr/bin/env bash
# Trial only, on a draft PR that never merges: the climb's CI held-out
# cases. The save job builds each held-out PR's base as main's
# swift-build-cache job would; the PR job restores it, checks out the merge
# the cold job built, and times the restored build. The candidate's hook,
# times script, fixed-environment script, and Package.swift flags are laid
# over each tree. Last, the Xcode-switch case builds a restored tree with
# another Xcode.
set -uo pipefail

out="${RUNNER_TEMP:?}/heldout"
builds="$RUNNER_TEMP/heldout-builds"
cand="$RUNNER_TEMP/candidate"
cases="$cand/heldout.tsv"
flags=(--only-use-versions-from-resolved-file --build-tests -debug-info-format none)
manifests="$HOME/Library/Caches/org.swift.swiftpm/manifests"
other_xcode=/Applications/Xcode_27.1.app
export GIT_AUTHOR_NAME=trial GIT_AUTHOR_EMAIL=trial@invalid GIT_COMMITTER_NAME=trial GIT_COMMITTER_EMAIL=trial@invalid
mkdir -p "$out" "$builds"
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

stash_candidate() {
  mkdir -p "$cand"
  cp trial/heldout.tsv "$cand/heldout.tsv"
  cp scripts/swift-build-warm.sh scripts/swift-build-times.py scripts/swift-fixed-env.sh "$cand/"
  python3 - app/Package.swift "$cand/flags.swift" <<'PY'
import sys
s = open(sys.argv[1]).read()
start = s.index("let skipLLVMVerification")
end = s.index("}\n", start) + 2
open(sys.argv[2], "w").write(s[start:end] + "\n")
PY
  git rev-parse HEAD >"$cand/head"
}

checkout_tree() {
  [ ! -e app/.build ] || { echo "app/.build present before checkout" >&2; exit 1; }
  git checkout -q -f --detach "$1" && git clean -qfdx -- app || { echo "checkout $1 failed" >&2; exit 1; }
  cp "$cand/swift-build-warm.sh" "$cand/swift-build-times.py" "$cand/swift-fixed-env.sh" scripts/
  python3 - app/Package.swift "$cand/flags.swift" <<'PY'
import sys
path, flags = sys.argv[1], open(sys.argv[2]).read()
s = open(path).read()
if "disable-llvm-verify" not in s:
    anchor = "let package = Package("
    assert s.count(anchor) == 1, "no single Package( anchor"
    s = s.replace(anchor, flags + anchor)
    open(path, "w").write(s)
PY
}

merge_commit() {
  local tree
  tree=$(git merge-tree --write-tree "$2" "$1" | head -n1) || exit 1
  git commit-tree "$tree" -p "$2" -p "$1" -m "held-out merge of $1 into $2"
}

build() {
  local name=$1 start end rc first
  start=$(now)
  (cd app && bash ../scripts/swift-fixed-env.sh swift build "${flags[@]}") 2>&1 | stamp >"$out/$name.log"
  rc=${PIPESTATUS[0]}
  end=$(now)
  first=$(grep -m1 -E 'Building for|Compiling|Planning' "$out/$name.log" | sed -E 's/^[^ ]+ \+ *([0-9.]+) .*/\1/')
  BUILD_SECONDS=$(elapsed "$start" "$end")
  BUILD_RC=$rc
  BUILD_FIRST=${first:-none}
}

fetch_all() {
  cut -f2,3 "$cases" | tr '\t' '\n' | sort -u | xargs git fetch -q --no-tags origin || exit 1
}

case "${1:-}" in
  save)
    stash_candidate
    fetch_all
    for base in $(cut -f3 "$cases" | sort -u); do
      checkout_tree "$base"
      build "save-$base"
      echo "TRIAL cold $base: rc=$BUILD_RC wall=$BUILD_SECONDS s"
      [ "$BUILD_RC" -eq 0 ] || exit 1
      start=$(now)
      bash scripts/swift-build-warm.sh save app || exit 1
      echo "TRIAL save hook $base: $(elapsed "$start" "$(now)") s, $(du -sk app/.build | awk '{print $1}') KiB"
      mkdir -p "$builds/$base"
      mv app/.build "$builds/$base/.build"
    done
    git checkout -q -f "$(cat "$cand/head")"
    ;;
  pr)
    stash_candidate
    fetch_all
    printf 'job\tcold_s\thook_s\thook_rc\tbuild_s\tfirst_line_s\trc\n' >"$out/summary.tsv"
    first_merge=
    while IFS=$'\t' read -r -u 3 job head base cold; do
      merge=$(merge_commit "$head" "$base")
      [ -n "$first_merge" ] || first_merge="$merge $base"
      checkout_tree "$merge"
      cp -c -R -p "$builds/$base/.build" app/.build
      rm -rf "$manifests"
      start=$(now)
      status=0
      bash scripts/swift-build-warm.sh restore app || status=$?
      hook=$(elapsed "$start" "$(now)")
      if [ "$status" -eq 3 ]; then rm -rf app/.build; elif [ "$status" -ne 0 ]; then exit "$status"; fi
      build "pr-$job"
      [ "$BUILD_RC" -eq 0 ] || failed=1
      printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$job" "$cold" "$hook" "$status" "$BUILD_SECONDS" \
        "$BUILD_FIRST" "$BUILD_RC" | tee -a "$out/summary.tsv"
      rm -rf app/.build
    done 3<"$cases"
    read -r merge base <<<"$first_merge"
    echo "TRIAL xcode-switch: this Xcode $(xcodebuild -version | awk '/^Build version/ {print $3}')" \
      "$(swift --version 2>&1 | grep -o 'swiftlang-[^ )]*' | head -n1)"
    if [ -d "$other_xcode" ]; then
      echo "TRIAL xcode-switch: other Xcode $(DEVELOPER_DIR=$other_xcode xcodebuild -version | awk '/^Build version/ {print $3}')" \
        "$(DEVELOPER_DIR=$other_xcode swift --version 2>&1 | grep -o 'swiftlang-[^ )]*' | head -n1)"
      checkout_tree "$merge"
      cp -c -R -p "$builds/$base/.build" app/.build
      rm -rf "$manifests"
      bash scripts/swift-build-warm.sh restore app || exit 1
      touch "$out/xcode-switch.marker"
      DEVELOPER_DIR=$other_xcode build xcode-switch
      total=$(find app/.build/out/Intermediates.noindex -name '*.o' | wc -l | tr -d ' ')
      rebuilt=$(find app/.build/out/Intermediates.noindex -name '*.o' -newer "$out/xcode-switch.marker" | wc -l | tr -d ' ')
      echo "TRIAL xcode-switch: rc=$BUILD_RC wall=$BUILD_SECONDS s, objects rebuilt $rebuilt of $total"
      grep -E 'error|Build complete' "$out/xcode-switch.log" | tail -n 5
      rm -rf app/.build
    else
      echo "TRIAL xcode-switch: $other_xcode absent" >&2
      failed=1
    fi
    git checkout -q -f "$(cat "$cand/head")"
    exit "$failed"
    ;;
  report)
    column -t -s $'\t' "$out/summary.tsv" 2>/dev/null || true
    for f in "$out"/*.log; do
      echo "--- $(basename "$f") (head and tail)"
      head -n 4 "$f" | cut -c1-200
      tail -n 2 "$f" | cut -c1-200
    done
    ;;
  *)
    echo "usage: swift-heldout-trial.sh save|pr|report" >&2
    exit 2
    ;;
esac
