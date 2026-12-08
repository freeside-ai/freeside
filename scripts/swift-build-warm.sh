#!/usr/bin/env bash
set -euo pipefail

prune_regenerable() {
  local build="${1:?}/.build"
  rm -rf "$build/repositories" "$build/out/ModuleCache.noindex" "$build/out/v5" \
    "$build/out/SDKStatCaches.noindex"
  if [ -d "$build/out/Products/Debug" ]; then
    find "$build/out/Products/Debug" -mindepth 1 -maxdepth 1 \
      \( -name '*.a' -o -name '*.o' -o -name swift-openapi-generator \) \
      -exec rm -rf {} +
  fi
}

case "$1" in
  save)
    python3 scripts/swift-build-times.py record "$2" "$2/.build/source-times.tsv"
    prune_regenerable "$2"
    ;;
  restore) python3 scripts/swift-build-times.py apply "$2" "$2/.build/source-times.tsv" ;;
  *) echo "usage: swift-build-warm.sh save|restore <app>" >&2; exit 2 ;;
esac
