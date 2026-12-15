#!/usr/bin/env bash
# Renders the production icon's two Icon Composer layers,
# Apps/macOS/AppIcon.icon/Assets/Freeside-{light,dark}.png, from the
# one-color A1 Taper mark (Apps/macOS/FreesideTaperMono.svg). The mark's
# 100-unit square is centered at 74% of the icon on a full-bleed ground;
# the system applies the mask. The mark renders at 16x (12,128 px) and is
# downsampled to its 758 px with a Mitchell filter before it is composited,
# so the orbit's thin left tip stays continuous at Dock size. Only the
# production icon supersamples; the dev icon and menu mark render once.
# Needs rsvg-convert and magick; output is byte-stable across runs.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source="$here/../Apps/macOS/FreesideTaperMono.svg"
assets="$here/../Apps/macOS/AppIcon.icon/Assets"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

for tool in rsvg-convert magick; do
    command -v "$tool" >/dev/null 2>&1 || {
        echo "generate-mac-icon: $tool is required" >&2
        exit 1
    }
done

size=1024
mark_size=758
supersample=16
render_size=$((mark_size * supersample))

render() {
    local mark=$1 ground=$2 out=$3
    sed "s/currentColor/$mark/" "$source" >"$work/mark.svg"
    rsvg-convert -w "$render_size" -h "$render_size" "$work/mark.svg" -o "$work/large.png"
    magick "$work/large.png" -filter Mitchell -resize "${mark_size}x${mark_size}" "$work/mark.png"
    magick -size "${size}x${size}" "xc:$ground" \
        "$work/mark.png" -gravity center -compose Over -composite \
        -depth 8 -alpha set -define png:color-type=6 \
        -define png:exclude-chunks=date,time \
        "PNG32:$out"
}

render '#EEEEEB' '#212120' "$assets/Freeside-light.png"
render '#C2912E' '#131416' "$assets/Freeside-dark.png"
echo "wrote $assets/Freeside-light.png and Freeside-dark.png"
