#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
python3 -I - <<'PY'
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

source = Path("daemon/internal/cleanupprojection/testdata/upstream")
with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp)
    def build(inputs, name, expected):
        result = subprocess.run([sys.executable, "-I", "scripts/package-cleanup-projection.py",
                                 "--inputs", inputs, root / name], capture_output=True)
        if (result.returncode == 0) != expected:
            raise SystemExit(f"{name}: unexpected packaging result {result.stderr}")
        return result.stdout

    if build(source, "first", True) != build(source, "second", True):
        raise SystemExit("different release pins")
    for name in ("first", "second"):
        subprocess.run(["diff", "-r", source, root / name], check=True)
    for n, path in enumerate(("export/manifest.tsv", "vectors.json",
                              "export/evaluators/tracker-refresh.awk", "extra")):
        copy = root / str(n)
        shutil.copytree(source, copy)
        target = copy / path
        if path == "vectors.json":
            data = target.read_bytes()
            target.write_bytes(data.replace(b"decision", b"wrong", 1))
        else:
            with target.open("ab") as file:
                file.write(b"x")
        build(copy, "bad", False)
    program = root / "second/export/evaluators/unit-dependencies.awk"
    program.unlink()
    program.symlink_to((source / "export/evaluators/unit-dependencies.awk").resolve())
    build(root / "second", "link", False)
PY
