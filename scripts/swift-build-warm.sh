#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  save) python3 scripts/swift-build-times.py record "$2" "$2/.build/source-times.tsv" ;;
  restore) python3 scripts/swift-build-times.py apply "$2" "$2/.build/source-times.tsv" ;;
  *) echo "usage: swift-build-warm.sh save|restore <app>" >&2; exit 2 ;;
esac
