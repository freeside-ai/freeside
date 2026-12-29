#!/usr/bin/env bash
# Verify the offline release, optionally reproducing it in a new directory.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
python3 -I - "$root/daemon/internal/landreadiness/testdata/release" "$@" <<'PY'
import hashlib
import pathlib
import sys

if len(sys.argv) > 4:
    sys.exit("usage: package-land-readiness.sh [new-directory [release]]")
source = pathlib.Path(sys.argv[3] if len(sys.argv) == 4 else sys.argv[1])
if source.is_symlink() or not source.is_dir():
    sys.exit("invalid release root")
files = {}
for path in source.rglob("*"):
    name = path.relative_to(source).as_posix()
    if path.is_symlink():
        sys.exit("release link")
    if path.is_dir() and name in ("export", "export/evaluators", "export/vectors"):
        continue
    info = path.stat()
    if not path.is_file() or info.st_mode & 0o111 or info.st_nlink != 1 or info.st_size > 1048576:
        sys.exit("invalid release entry")
    files[name] = path.read_bytes()
inventory = "".join(f"{n}\t{hashlib.sha256(files[n]).hexdigest()}\n" for n in sorted(files))
if hashlib.sha256(inventory.encode()).hexdigest() != "06ff028fbae93a0d2e54412f3b744787e32d51548aff52a40badc5ca91b0c933":
    sys.exit("unapproved release")
if len(sys.argv) >= 3:
    target = pathlib.Path(sys.argv[2])
    target.mkdir(mode=0o700)
    for name, data in files.items():
        path = target / name
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("xb") as f:
            f.write(data)
PY
