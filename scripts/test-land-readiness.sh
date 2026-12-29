#!/usr/bin/env bash
# Exercise offline reproduction and substitutions without running AWK.
set -euo pipefail
cd "$(dirname "$0")/.."
temp=$(mktemp -d)
readonly temp
trap 'rm -rf "$temp"' EXIT
package=scripts/package-land-readiness.sh
bash "$package" "$temp/release"
diff -r daemon/internal/landreadiness/testdata/release "$temp/release"
refuse() {
  if bash "$package" "$temp/new" "$temp/release" 2>/dev/null || [[ -e $temp/new ]]; then
    echo "accepted $1" >&2
    exit 1
  fi
}
dir=$temp/release/export
program=$dir/evaluators/readiness.awk
chmod u+x "$program"
refuse executable
chmod u-x "$program"
mv "$program" "$temp/original"
refuse missing
ln -s "$temp/original" "$program"
refuse symlink
unlink "$program"
ln "$temp/original" "$program"
refuse alias
unlink "$program"
mv "$temp/original" "$program"
touch "$dir/extra"
refuse extra
mv "$dir/extra" "$temp/extra"
python3 -I - "$program" "$dir/manifest.tsv" <<'PY'
import hashlib
import pathlib
import sys
program, manifest = map(pathlib.Path, sys.argv[1:])
old = hashlib.sha256(program.read_bytes()).hexdigest()
program.write_bytes(b"BEGIN { exit 0 }\n")
manifest.write_text(manifest.read_text().replace(old, hashlib.sha256(program.read_bytes()).hexdigest()))
PY
refuse substitution
