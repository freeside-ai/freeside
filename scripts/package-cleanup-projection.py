import argparse
import hashlib
import json
import os
from pathlib import Path
import stat
import subprocess

PACKAGE = Path(__file__).resolve().parents[1] / "daemon/internal/cleanupprojection"
RELEASE = "2967bc8c23cd9eacd6d0e753a71a21a6a58defcabad63b6e2b3ad2ee74c4f4e3"
PREFIX = "skills/merge-cleanup/"
MANIFEST = "export/manifest.tsv"
VECTORS = "export/vectors/"


def require(ok, message):
    if not ok:
        raise SystemExit(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def git_files(repo, commit):
    def git(*args, data=None):
        return subprocess.run(
            ["git", "--no-replace-objects", "-C", repo, *args],
            input=data, stdout=subprocess.PIPE, check=True,
            env={"PATH": os.environ["PATH"], "GIT_NO_LAZY_FETCH": "1"},
        ).stdout

    tree = git("ls-tree", "-rz", commit, "--", "LICENSE", PREFIX + "SKILL.md", PREFIX + "export")
    files = {}
    for entry in tree.rstrip(b"\0").split(b"\0"):
        meta, path = entry.decode("ascii").split("\t")
        mode, kind, oid = meta.split()
        require((mode, kind) == ("100644", "blob"), path)
        files[path.removeprefix(PREFIX)] = oid
    blobs = git("cat-file", "--batch", data="".join(oid + "\n" for oid in files.values()).encode())
    for path, oid in files.items():
        line, blobs = blobs.split(b"\n", 1)
        key, kind, size = line.decode().split()
        require(key == oid and kind == "blob", path)
        files[path], blobs = blobs[:int(size)], blobs[int(size) + 1:]
    return files


def read_tree(root):
    require(not root.is_symlink() and root.is_dir(), str(root))
    files = {}
    for path in root.rglob("*"):
        mode = path.lstat().st_mode
        if stat.S_ISDIR(mode):
            continue
        require(stat.S_ISREG(mode) and not mode & 0o111, str(path))
        files[str(path.relative_to(root))] = path.read_bytes()
    return files


def pack(files):
    vectors = {k: v.decode() for k, v in files.items() if k.startswith(VECTORS)}
    result = {k: v for k, v in files.items() if k not in vectors}
    result["vectors.json"] = (json.dumps(vectors, indent=2, sort_keys=True) + "\n").encode()
    return result


def main():
    parser = argparse.ArgumentParser()
    source = parser.add_mutually_exclusive_group()
    source.add_argument("--git", type=Path)
    source.add_argument("--inputs", type=Path, default=PACKAGE / "testdata/upstream")
    parser.add_argument("output", type=Path, nargs="?")
    args = parser.parse_args()
    descriptor = (PACKAGE / "release.json").read_bytes()
    release = json.loads(descriptor)
    require(digest(descriptor) == RELEASE, "unreviewed release")
    profile = PACKAGE / "profile.sb"
    require(not profile.is_symlink() and digest(profile.read_bytes()) == release["profile"], "profile")
    if args.git:
        files = git_files(args.git, release["source"].split("@")[1])
    else:
        original = read_tree(args.inputs)
        files = original.copy()
        vectors = json.loads(files.pop("vectors.json"))
        files.update({k: v.encode() for k, v in vectors.items()})
        require(original == pack(files), "noncanonical package")
    manifest = files[MANIFEST]
    require(digest(manifest) == release["manifest"], "manifest")
    expected = {MANIFEST: release["manifest"], "LICENSE": release["license"], "SKILL.md": release["view"]}
    count = 0
    for row in manifest.decode().splitlines():
        f = row.split("\t")
        if f[0] == "guidance":
            expected[f[2]] = f[3][7:]
        if f[0] == "evaluator":
            expected[f[3]] = f[4][7:]
        if f[0] == "vector":
            count += 1
            expected[f[4]] = f[5][7:]
            expected[f[6]] = f[7][7:]
    require(count == 136 and files.keys() == expected.keys(), "file set or coverage")
    for path, data in files.items():
        require(digest(data) == expected[path], path)
    if args.output is None:
        print(RELEASE)
        return
    args.output.mkdir()
    for name, data in pack(files).items():
        path = args.output / name
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("xb") as output:
            output.write(data)
    print(RELEASE)


if __name__ == "__main__":
    main()
