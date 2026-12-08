#!/usr/bin/env bash
set -euo pipefail

manifest_cache="${HOME:?}/Library/Caches/org.swift.swiftpm/manifests"

prune_regenerable() {
  local build="${1:?}/.build"
  rm -rf "$build/repositories" "$build/out/ModuleCache.noindex" "$build/out/v5" \
    "$build/out/SDKStatCaches.noindex"
  if [ -d "$build/out/Products/Debug" ]; then
    find "$build/out/Products/Debug" -mindepth 1 -maxdepth 1 \
      \( -name '*.a' -o -name '*.o' \) -exec rm -rf {} +
  fi
}

case "$1" in
  save)
    python3 scripts/swift-build-times.py record "$2" "$2/.build/source-times.tsv"
    prune_regenerable "$2"
    rm -rf "${2:?}/.build/swiftpm-manifests"
    if [ -d "$manifest_cache" ]; then
      cp -R "$manifest_cache" "$2/.build/swiftpm-manifests"
    fi
    ;;
  restore)
    python3 scripts/swift-build-times.py apply "$2" "$2/.build/source-times.tsv"
    if [ -d "$2/.build/swiftpm-manifests" ]; then
      mkdir -p "$manifest_cache"
      cp -R "$2/.build/swiftpm-manifests/." "$manifest_cache/"
      rm -rf "${2:?}/.build/swiftpm-manifests"
    fi
    ;;
  *) echo "usage: swift-build-warm.sh save|restore <app>" >&2; exit 2 ;;
esac
