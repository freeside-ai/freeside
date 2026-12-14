#!/usr/bin/env bash
# Renders Apps/macOS/FreesideMenuMark.png, the menu-bar template source,
# from the one-color A1 Taper mark (Apps/macOS/FreesideTaperMono.svg): the
# F, the orbit, and the satellite, centered on a transparent 96 px canvas.
# Needs rsvg-convert and magick; output is byte-stable across runs.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source="$here/../Apps/macOS/FreesideTaperMono.svg"
out="$here/../Apps/macOS/FreesideMenuMark.png"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

sed "s/currentColor/#000000/" "$source" >"$work/mark.svg"
rsvg-convert -w 84 -h 84 "$work/mark.svg" -o "$work/mark.png"
magick "$work/mark.png" -background none -gravity center -extent 96x96 \
    -depth 8 -alpha set -define png:color-type=6 \
    -define png:exclude-chunks=date,time \
    "PNG32:$out"
echo "wrote $out"
