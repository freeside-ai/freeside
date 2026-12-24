#!/usr/bin/env python3

from __future__ import annotations

import argparse
from collections import Counter
from dataclasses import dataclass
from datetime import datetime, timezone
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import re
import resource
import shutil
import statistics
import subprocess
import sys
import tempfile
import threading
import time

SCRIPT_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPT_DIR.parent
OVERLAY_SRC_DIR = SCRIPT_DIR / "cordoned-verify-bench"

FIXTURE_COMMIT = "bfe00cb5f8e3c33f1a2b44cd34cebddafe4cb275"
FIXTURE_PROD_PATH = "daemon/internal/engine/operator_feedback_retry.go"
FIXTURE_TEST_PATH = "daemon/internal/engine/operator_feedback_test.go"
FIXTURE_EXPECTED_PATHS = (FIXTURE_PROD_PATH, FIXTURE_TEST_PATH)
FULL_RECIPE_CONTROL_PATH = ".freeside/verify.json"

SAFE_LABEL_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")
SHA1_RE = re.compile(r"^[0-9a-f]{40}$")
SHA256_DIGEST_RE = re.compile(r"^sha256:[0-9a-f]{64}$")
DIFF_INDEX_RE = re.compile(rb"^index [0-9a-f]+\.\.[0-9a-f]+(?: [0-9]+)?\n", re.MULTILINE)

SAFE_GIT_CONFIG = (
    "-c", "core.hooksPath=/dev/null",
    "-c", "core.fsmonitor=false",
    "-c", "core.autocrlf=false",
    "-c", "commit.gpgsign=false",
    "-c", "tag.gpgsign=false",
    "-c", "protocol.ext.allow=never",
    "-c", "init.defaultBranch=main",
    "-c", "user.name=Freeside Bench",
    "-c", "user.email=bench@freeside.invalid",
)

SAFE_ENV_ALLOWLIST = (
    "GOFLAGS",
    "GOMEMLIMIT",
    "GOMAXPROCS",
    "DAEMON_TEST_MAX_RUNS",
    "DAEMON_TEST_INTEGRATION_PARTITIONS",
    "DAEMON_TEST_SANDBOX",
    "DAEMON_TEST_HEARTBEAT_SECONDS",
    "FREESIDE_GOCACHE_LIMIT_GB",
    "APP_MACVERIFY",
)
FINGERPRINT_MATCH_FIELDS = (
    "host_id",
    "system",
    "machine",
    "macos_version",
    "macos_build",
    "hw_model",
    "ncpu",
    "mem_bytes",
    "go_version",
    "swift_version",
    "xcode_version",
    "git_version",
    "git_sha256",
    "golangci_lint_version",
    "claude_sha256",
    "env_overrides_set",
    "env_overrides_sha256",
)
WORKLOAD_MATCH_FIELDS = (
    "fixture",
    "fixture_commit",
    "fixture_patch_sha256",
    "cache_mode",
    "cache_state",
    "fresh_change",
    "max_places_requested",
)

GO_BUILD_PROGRAMS = frozenset({"go", "compile", "link", "cgo", "asm", "vet", "golangci-lint"})
SWIFT_BUILD_PROGRAMS = frozenset({
    "swift", "swift-build", "swift-test", "swift-frontend", "swift-driver",
    "swiftc", "swift-format", "clang", "clang++", "ld", "xcodebuild",
})
CI_RUNNER_PROGRAMS = frozenset({"Runner.Worker"})
SYSTEM_SERVICES = frozenset({"kernel_task", "mds_stores", "mds", "fseventsd", "WindowServer", "XprotectService"})
HIGH_CPU_RIVAL_PCT = 80.0
IDLE_ORPHAN_MIN_AGE_SEC = 24 * 3600
IDLE_ORPHAN_MAX_CPU_PCT = 1.0
MAX_SLOT_DIR_LEN = 48


@dataclass(frozen=True)
class PreparedSide:
    sha: str
    obj_type: str
    src_dir: Path
    bin_path: Path
    build_sec: float


def validate_label(label: str) -> str:
    if not SAFE_LABEL_RE.fullmatch(label) or ".." in label:
        raise ValueError(f"invalid label {label!r}: must match {SAFE_LABEL_RE.pattern} without '..'")
    return label


def safe_rmtree(path: Path, allowed_root: Path) -> None:
    resolved_root = allowed_root.resolve()
    if path.is_symlink():
        raise RuntimeError(f"refusing to delete symlink {path}")
    resolved_path = path.resolve()
    if resolved_path != resolved_root and resolved_root not in resolved_path.parents:
        raise RuntimeError(f"refusing to delete {resolved_path} outside {resolved_root}")
    if path.exists():
        shutil.rmtree(path)


def make_private_dir(path: Path, gid: int) -> Path:
    path.mkdir(parents=False, mode=0o700)
    os.chown(path, -1, gid)
    return path


def write_json_exclusive(path: Path, allowed_root: Path, payload: object) -> None:
    resolved_root = allowed_root.resolve()
    path.parent.mkdir(parents=True, exist_ok=True)
    resolved_parent = path.parent.resolve()
    if resolved_parent != resolved_root and resolved_root not in resolved_parent.parents:
        raise RuntimeError(f"refusing to write outside output root: {path}")
    target = resolved_parent / path.name
    if target.parent != resolved_root and resolved_root not in target.parents:
        raise RuntimeError(f"refusing to write outside output root: {target}")
    data = json.dumps(payload, indent=2) + "\n"
    with target.open("x", encoding="utf-8") as f:
        f.write(data)


def run_cmd_bytes(argv: list[str], *, cwd: Path | None = None, env: dict[str, str] | None = None) -> bytes:
    res = subprocess.run(
        argv,
        cwd=cwd,
        env=env,
        check=False,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    if res.returncode != 0:
        raise RuntimeError(f"command failed (exit {res.returncode}): {argv[0]}")
    return res.stdout


def run_cmd(argv: list[str], *, cwd: Path | None = None, env: dict[str, str] | None = None) -> str:
    return run_cmd_bytes(argv, cwd=cwd, env=env).decode("utf-8", errors="replace")


def clean_git_env() -> dict[str, str]:
    git_env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    git_env["GIT_CONFIG_GLOBAL"] = "/dev/null"
    git_env["GIT_CONFIG_NOSYSTEM"] = "1"
    git_env["GIT_TERMINAL_PROMPT"] = "0"
    git_env["GIT_ASKPASS"] = ""
    git_env["SSH_ASKPASS"] = ""
    return git_env


def safe_git_argv(*args: str) -> list[str]:
    return ["git", *SAFE_GIT_CONFIG, *args]


def run_git_bytes(args: list[str], *, cwd: Path) -> bytes:
    return run_cmd_bytes(safe_git_argv(*args), cwd=cwd, env=clean_git_env())


def run_git(args: list[str], *, cwd: Path) -> str:
    return run_git_bytes(args, cwd=cwd).decode("utf-8", errors="replace")


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 16), b""):
            h.update(chunk)
    return h.hexdigest()


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def normalize_patch(data: bytes) -> bytes:
    return DIFF_INDEX_RE.sub(b"", data)


def resolve_claude_cli(explicit: str | None) -> tuple[str, str, str]:
    candidate = explicit or shutil.which("claude")
    if not candidate:
        raise RuntimeError("claude binary not found on PATH; pass --claude-cli")
    resolved = Path(candidate).resolve()
    if not resolved.is_file():
        raise RuntimeError("claude binary path is not a regular file")
    return str(resolved), resolved.name, sha256_file(resolved)


def host_fingerprint(claude_name: str, claude_sha: str) -> dict:
    macos_version = run_cmd(["sw_vers", "-productVersion"]).strip()
    macos_build = run_cmd(["sw_vers", "-buildVersion"]).strip()
    hw_model = run_cmd(["sysctl", "-n", "hw.model"]).strip()
    ncpu = int(run_cmd(["sysctl", "-n", "hw.ncpu"]).strip())
    mem_bytes = int(run_cmd(["sysctl", "-n", "hw.memsize"]).strip())
    go_version = run_cmd(["go", "version"]).strip()
    swift_lines = run_cmd(["swift", "--version"]).splitlines()
    if not swift_lines:
        raise RuntimeError("swift --version produced no output")
    git_version = run_cmd(["git", "--version"], env=clean_git_env()).strip()
    git_binary = shutil.which("git")
    if not git_binary:
        raise RuntimeError("git unavailable")
    lint_lines = run_cmd(["golangci-lint", "--version"]).splitlines()
    if not lint_lines:
        raise RuntimeError("golangci-lint --version produced no output")
    if ncpu <= 0 or mem_bytes <= 0:
        raise RuntimeError("invalid host cpu or memory count")
    present_overrides = {k: os.environ[k] for k in SAFE_ENV_ALLOWLIST if k in os.environ}
    overrides_digest = sha256_bytes(json.dumps(present_overrides, sort_keys=True).encode("utf-8"))
    return {
        "captured_at": datetime.now(timezone.utc).isoformat(),
        "host_id": sha256_bytes(platform.node().encode()),
        "system": platform.system(),
        "machine": platform.machine(),
        "macos_version": macos_version,
        "macos_build": macos_build,
        "hw_model": hw_model,
        "ncpu": ncpu,
        "mem_bytes": mem_bytes,
        "go_version": go_version,
        "swift_version": swift_lines[0].strip(),
        "xcode_version": run_cmd(["xcodebuild", "-version"]).strip(),
        "git_version": git_version,
        "git_sha256": sha256_file(Path(git_binary)),
        "golangci_lint_version": lint_lines[0].strip(),
        "claude_cli_name": claude_name,
        "claude_sha256": claude_sha,
        "env_overrides_set": sorted(present_overrides.keys()),
        "env_overrides_sha256": overrides_digest,
    }


def memory_pressure_level() -> int:
    raw = run_cmd(["sysctl", "-n", "kern.memorystatus_vm_pressure_level"]).strip()
    return int(raw)


def parse_etime_seconds(raw: str) -> int:
    days = 0
    rest = raw.strip()
    if "-" in rest:
        day_part, rest = rest.split("-", 1)
        if not day_part.isdigit():
            return 0
        days = int(day_part)
    parts = rest.split(":")
    if len(parts) not in (2, 3) or not all(p.isdigit() for p in parts):
        return 0
    if len(parts) == 2:
        hours, mins, secs = 0, int(parts[0]), int(parts[1])
    else:
        hours, mins, secs = int(parts[0]), int(parts[1]), int(parts[2])
    return days * 86400 + hours * 3600 + mins * 60 + secs


def is_long_idle_orphan_test(pid: int, by_pid: dict[int, tuple[int, str, int, float, str]]) -> bool:
    seen: set[int] = set()
    cur = pid
    while cur > 1:
        if cur in seen or cur not in by_pid:
            return False
        seen.add(cur)
        ppid, stat, etime_sec, cpu, program = by_pid[cur]
        if (
            not program.endswith(".test")
            or stat[0] not in ("S", "I", "U", "R")
            or etime_sec < IDLE_ORPHAN_MIN_AGE_SEC
            or cpu >= IDLE_ORPHAN_MAX_CPU_PCT
        ):
            return False
        cur = ppid
    return cur == 1


def classify_competitor(
    pid: int,
    stat: str,
    cpu: float,
    program: str,
    by_pid: dict[int, tuple[int, str, int, float, str]],
) -> tuple[str | None, bool]:
    if stat and stat[0] in ("T", "Z"):
        return None, False
    if program in GO_BUILD_PROGRAMS:
        return "go-build", False
    if program in SWIFT_BUILD_PROGRAMS:
        return "swift-xcode-build", False
    if program in CI_RUNNER_PROGRAMS:
        return "ci-runner", False
    if program.endswith(".test"):
        if is_long_idle_orphan_test(pid, by_pid):
            return None, True
        return "go-test", False
    if cpu >= HIGH_CPU_RIVAL_PCT and program not in SYSTEM_SERVICES:
        return "high-cpu-rival", False
    return None, False


def sample_process_tree(root_pid: int, runs_root: str, slot_root: str) -> dict:
    raw = run_cmd(["ps", "-A", "-o", "pid=,ppid=,stat=,etime=,rss=,%cpu=,comm="])
    rows: list[tuple[int, int, str, int, float, float, str, str]] = []
    children_by_ppid: dict[int, list[int]] = {}
    parent_by_pid: dict[int, int] = {}
    info_by_pid: dict[int, tuple[float, float]] = {}
    meta_by_pid: dict[int, tuple[int, str, int, float, str]] = {}
    for line in raw.splitlines():
        parts = line.strip().split(None, 6)
        if len(parts) < 7:
            continue
        pid = int(parts[0])
        ppid = int(parts[1])
        stat = parts[2]
        etime_sec = parse_etime_seconds(parts[3])
        rss_kb = float(parts[4])
        cpu_pct = float(parts[5])
        exe = parts[6]
        program = Path(exe).name
        rows.append((pid, ppid, stat, etime_sec, rss_kb, cpu_pct, exe, program))
        children_by_ppid.setdefault(ppid, []).append(pid)
        parent_by_pid[pid] = ppid
        info_by_pid[pid] = (rss_kb, cpu_pct)
        meta_by_pid[pid] = (ppid, stat, etime_sec, cpu_pct, program)

    ancestors: set[int] = set()
    cur = os.getpid()
    while cur > 1 and cur not in ancestors:
        ancestors.add(cur)
        cur = parent_by_pid.get(cur, 0)

    owned: set[int] = set()
    if root_pid > 0:
        owned.add(root_pid)
    for pid, _, _, _, _, _, exe, _ in rows:
        if (runs_root and runs_root in exe) or (slot_root and slot_root in exe):
            owned.add(pid)
    stack = list(owned)
    while stack:
        node = stack.pop()
        for child in children_by_ppid.get(node, []):
            if child not in owned:
                owned.add(child)
                stack.append(child)

    total_rss_kb = sum(info_by_pid[p][0] for p in owned if p in info_by_pid)
    total_cpu = sum(info_by_pid[p][1] for p in owned if p in info_by_pid)

    system_cpu = {}
    competing: list[tuple[int, str]] = []
    ignored_orphans: set[int] = set()
    for pid, _, stat, _, _, cpu, _, program in rows:
        if pid in owned or pid in ancestors:
            continue
        if program in SYSTEM_SERVICES:
            system_cpu[program] = system_cpu.get(program, 0.0) + cpu
        category, is_orphan = classify_competitor(pid, stat, cpu, program, meta_by_pid)
        if is_orphan:
            ignored_orphans.add(pid)
        elif category is not None:
            competing.append((pid, category))
    return {
        "rss_mib": round(total_rss_kb / 1024.0, 2),
        "cpu_pct": round(total_cpu, 2),
        "owned_procs": len(owned),
        "competing": competing,
        "ignored_orphans": ignored_orphans,
        "orphan_peak_cpu_pct": max((info_by_pid[p][1] for p in ignored_orphans), default=0.0),
        "system_cpu": system_cpu,
    }


def resolve_clean_revision(spec: str, repo_root: Path) -> tuple[str, str]:
    if not spec or spec.startswith("-") or ":" in spec or any(c.isspace() or ord(c) < 32 for c in spec):
        raise RuntimeError(f"invalid git revision specifier: {spec!r}")
    if spec.startswith(("/", ".", "~")) or Path(spec).exists():
        raise RuntimeError("refusing filesystem path; pass a trusted local git commit or tree object in this repository")
    toplevel = Path(run_git(["rev-parse", "--show-toplevel"], cwd=repo_root).strip()).resolve()
    if toplevel != repo_root.resolve():
        raise RuntimeError("repository root mismatch")
    sha = run_git(["rev-parse", "--verify", "--quiet", f"{spec}^{{object}}"], cwd=repo_root).strip()
    if not SHA1_RE.fullmatch(sha):
        raise RuntimeError(f"unexpected object hash for {spec!r}")
    obj_type = run_git(["cat-file", "-t", sha], cwd=repo_root).strip()
    if obj_type not in ("commit", "tree"):
        raise RuntimeError(f"unsupported git object type {obj_type!r} for {spec!r}")
    for required_file in ("daemon/go.mod", ".freeside/verify.json", "scripts/check.sh"):
        run_git(["cat-file", "-e", f"{sha}:{required_file}"], cwd=repo_root)
    return sha, obj_type


def extract_fixture_patches(repo_root: Path, dest_dir: Path) -> tuple[Path, Path]:
    names = [
        line
        for line in run_git(["diff", "--name-only", f"{FIXTURE_COMMIT}^1", FIXTURE_COMMIT], cwd=repo_root).splitlines()
        if line
    ]
    if tuple(sorted(names)) != FIXTURE_EXPECTED_PATHS:
        raise RuntimeError(f"fixture commit {FIXTURE_COMMIT} changed unexpected paths")
    full_bytes = run_git_bytes(
        ["diff", "--no-ext-diff", f"{FIXTURE_COMMIT}^1", FIXTURE_COMMIT],
        cwd=repo_root,
    )
    test_bytes = run_git_bytes(
        ["diff", "--no-ext-diff", f"{FIXTURE_COMMIT}^1", FIXTURE_COMMIT, "--", FIXTURE_TEST_PATH],
        cwd=repo_root,
    )
    if not full_bytes or not test_bytes:
        raise RuntimeError(f"fixture commit {FIXTURE_COMMIT} produced empty diff")
    full_path = dest_dir / "4794.patch"
    test_path = dest_dir / "4794-test.patch"
    full_path.write_bytes(full_bytes)
    test_path.write_bytes(test_bytes)
    return full_path, test_path


def materialize_clean_source(repo_root: Path, sha: str, dest: Path) -> Path:
    dest.mkdir(parents=True, exist_ok=True)
    archive = subprocess.Popen(
        safe_git_argv("archive", sha),
        cwd=repo_root,
        env=clean_git_env(),
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    tar = subprocess.Popen(["tar", "-x", "-C", str(dest)], stdin=archive.stdout, stderr=subprocess.PIPE)
    if archive.stdout is None:
        raise RuntimeError("git archive stdout missing")
    archive.stdout.close()
    _, _ = tar.communicate()
    _, _ = archive.communicate()
    if archive.returncode != 0 or tar.returncode != 0:
        raise RuntimeError(f"git archive extraction failed ({archive.returncode}, {tar.returncode})")
    return dest


def make_safe_probe(src_probe: Path, dst_probe: Path) -> None:
    text = src_probe.read_text(encoding="utf-8")
    replacements = (
        (
            "\t\tif err = os.Mkdir(c.Path, 0o700); err == nil {\n\t\t\t_ = os.Remove(c.Path)\n\t\t}",
            "\t\tif err = os.Mkdir(c.Path, 0o700); err == nil {\n\t\t}",
        ),
        (
            "\t\tif f, err = os.OpenFile(c.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {\n\t\t\t_ = f.Close()\n\t\t\t_ = os.Remove(c.Path)\n\t\t}",
            "\t\tif f, err = os.OpenFile(c.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {\n\t\t\t_ = f.Close()\n\t\t}",
        ),
        (
            "\tif err == nil {\n\t\t_ = os.Remove(link)\n\t}",
            "\tif err == nil {\n\t}",
        ),
    )
    for old, new in replacements:
        if text.count(old) != 1:
            raise RuntimeError(f"expected unique probe cleanup pattern in {src_probe.name}")
        text = text.replace(old, new, 1)
    dst_probe.write_text(text, encoding="utf-8")


def make_bench_launch(src_launch: Path, dst_launch: Path, gocache_dir: Path, slot_dir: Path) -> None:
    gocache_str = str(gocache_dir)
    slot_str = str(slot_dir)
    for val in (gocache_str, slot_str):
        if "\n" in val or "\r" in val or "\x00" in val:
            raise RuntimeError("invalid private path for bench launcher overlay")
    text = src_launch.read_text(encoding="utf-8")
    pin = '\t\t"HOME=" + cfg.Home,'
    if text.count(pin) != 1:
        raise RuntimeError(f"expected unique launchEnv HOME pin in {src_launch.name}")
    replacement = (
        f"{pin}\n"
        f'\t\t"GOCACHE=" + {json.dumps(gocache_str)},\n'
        f'\t\t"DAEMON_TEST_STATE_DIR=" + {json.dumps(slot_str)},'
    )
    dst_launch.write_text(text.replace(pin, replacement, 1), encoding="utf-8")


def build_harness(src_dir: Path, work_dir: Path, gocache_dir: Path, slot_dir: Path) -> Path:
    daemon_dir = src_dir / "daemon"
    safe_probe = work_dir / "probe_safe.go"
    bench_launch = work_dir / "launch_bench.go"
    make_safe_probe(daemon_dir / "internal" / "cordon" / "probe.go", safe_probe)
    make_bench_launch(daemon_dir / "internal" / "cordon" / "launch.go", bench_launch, gocache_dir, slot_dir)
    overlay = {
        "Replace": {
            str(daemon_dir / "internal" / "cordon" / "probe.go"): str(safe_probe),
            str(daemon_dir / "internal" / "cordon" / "launch.go"): str(bench_launch),
            str(daemon_dir / "internal" / "daemoncompose" / "bench_cordon_overlay.go"): str(
                OVERLAY_SRC_DIR / "bench_cordon_overlay.go"
            ),
            str(daemon_dir / "internal" / "engine" / "bench_engine_overlay.go"): str(
                OVERLAY_SRC_DIR / "bench_engine_overlay.go"
            ),
            str(daemon_dir / "cmd" / "verifybench4817" / "main.go"): str(
                OVERLAY_SRC_DIR / "main.go"
            ),
        }
    }
    overlay_path = work_dir / "overlay.json"
    overlay_path.write_text(json.dumps(overlay, indent=2) + "\n", encoding="utf-8")
    bin_path = work_dir / "verifybench4817"
    run_cmd(
        ["go", "build", "-overlay", str(overlay_path), "-o", str(bin_path), "./cmd/verifybench4817"],
        cwd=daemon_dir,
    )
    return bin_path


def prepare_side(
    spec: str, tag: str, temp_root: Path, gocache_dir: Path, slot_dir: Path
) -> PreparedSide:
    sha, obj_type = resolve_clean_revision(spec, REPO_ROOT)
    src_dir = materialize_clean_source(REPO_ROOT, sha, temp_root / f"src-{tag}")
    build_dir = temp_root / f"build-{tag}"
    build_dir.mkdir(parents=True, exist_ok=True)
    b0 = time.monotonic()
    bin_path = build_harness(src_dir, build_dir, gocache_dir, slot_dir)
    return PreparedSide(
        sha=sha,
        obj_type=obj_type,
        src_dir=src_dir,
        bin_path=bin_path,
        build_sec=time.monotonic() - b0,
    )


def populate_fixture_repo(src_dir: Path, fixture_repo: Path, full_patch_file: Path, *, reverse: bool = False) -> str:
    shutil.copytree(src_dir, fixture_repo, symlinks=True)
    run_git(["init", "-q", "--template="], cwd=fixture_repo)
    if not reverse:
        run_git(["apply", "--reverse", str(full_patch_file)], cwd=fixture_repo)
    run_git(["add", "-A"], cwd=fixture_repo)
    run_git(["commit", "-q", "-m", "base revision"], cwd=fixture_repo)
    return run_git(["rev-parse", "HEAD"], cwd=fixture_repo).strip()


def apply_fixture_edit(
    fixture_repo: Path,
    base_sha: str,
    fixture: str,
    full_patch_file: Path,
    test_patch_file: Path,
    *,
    reverse: bool = False,
) -> tuple[str, list[dict], str]:
    if fixture == "daemon-only":
        run_git(["apply", *(["--reverse"] if reverse else []), str(full_patch_file)], cwd=fixture_repo)
        expected_paths = sorted(FIXTURE_EXPECTED_PATHS)
        expected_go_patch = full_patch_file.read_bytes()
    elif fixture == "failing-daemon":
        run_git(["apply", "--include", FIXTURE_TEST_PATH, str(full_patch_file)], cwd=fixture_repo)
        expected_paths = [FIXTURE_TEST_PATH]
        expected_go_patch = test_patch_file.read_bytes()
    elif fixture == "full-recipe":
        run_git(["apply", str(full_patch_file)], cwd=fixture_repo)
        with (fixture_repo / FULL_RECIPE_CONTROL_PATH).open("ab") as f:
            f.write(b"\n")
        expected_paths = sorted([FULL_RECIPE_CONTROL_PATH, *FIXTURE_EXPECTED_PATHS])
        expected_go_patch = full_patch_file.read_bytes()
    else:
        raise ValueError(f"unknown fixture: {fixture}")

    changed_paths = sorted(p for p in run_git(["diff", "--name-only"], cwd=fixture_repo).splitlines() if p)
    if changed_paths != expected_paths:
        raise RuntimeError(f"fixture {fixture} modified unexpected paths: {changed_paths}")

    run_git(["add", "--"] + changed_paths, cwd=fixture_repo)
    run_git(["commit", "-q", "-m", f"fixture {fixture}"], cwd=fixture_repo)
    head_sha = run_git(["rev-parse", "HEAD"], cwd=fixture_repo).strip()

    go_paths = [p for p in changed_paths if p != FULL_RECIPE_CONTROL_PATH]
    diff_range = f"{head_sha}..{base_sha}" if reverse else f"{base_sha}..{head_sha}"
    applied_go_diff = run_git_bytes(["diff", "--no-ext-diff", diff_range, "--"] + go_paths, cwd=fixture_repo)
    norm_go_diff = normalize_patch(applied_go_diff)
    if norm_go_diff != normalize_patch(expected_go_patch):
        raise RuntimeError(f"applied fixture diff diverged from expected {FIXTURE_COMMIT} patch")

    if fixture == "full-recipe":
        patch_sha = sha256_bytes(norm_go_diff + b"\n---full-recipe:.freeside/verify.json+LF\n")
    elif reverse:
        patch_sha = sha256_bytes(b"reverse\n" + norm_go_diff)
    else:
        patch_sha = sha256_bytes(norm_go_diff)

    changes = []
    for rel in changed_paths:
        p = fixture_repo / rel
        mode = "100755" if os.access(p, os.X_OK) else "100644"
        changes.append({
            "path": rel,
            "kind": "modified",
            "mode": mode,
            "digest": "sha256:" + sha256_file(p),
        })
    return head_sha, changes, patch_sha


def cache_is_populated(gocache_dir: Path) -> bool:
    return gocache_dir.is_dir() and any(gocache_dir.iterdir())


def resolve_cache_state(cache_mode: str, gocache_dir: Path) -> str:
    if cache_mode == "cold":
        return "cold"
    populated = cache_is_populated(gocache_dir)
    if cache_mode == "warm":
        return "warm" if populated else "first-use-cold"
    return "uncached-tests-warm" if populated else "uncached-tests-first-use-cold"


def verify_encoding_digest(version: str, value: object) -> str:
    body = json.dumps(
        {"version": version, "value": value},
        separators=(",", ":"),
        ensure_ascii=False,
    ).encode("utf-8")
    return "sha256:" + sha256_bytes(body)


def rule_matches_path(rule: str, path: str) -> bool:
    return path == rule or (rule.endswith("/") and path.startswith(rule))


def expected_skip_proofs(recipe: dict, changed_paths: list[str]) -> dict[int, dict[str, str]]:
    paths = sorted(set(changed_paths))
    run_all_on = recipe.get("run_all_on") or []
    if not paths or any(rule_matches_path(r, p) for r in run_all_on for p in paths):
        return {}
    changes_digest = verify_encoding_digest("freeside-recipe-changes-v1", paths)
    proofs: dict[int, dict[str, str]] = {}
    for idx, entry in enumerate(recipe.get("commands") or []):
        rules = entry.get("paths") if isinstance(entry, dict) else None
        if rules is None or any(rule_matches_path(r, p) for r in rules for p in paths):
            continue
        proofs[idx] = {
            "rule_digest": verify_encoding_digest(
                "freeside-recipe-rule-v1",
                {"paths": rules, "run_all_on": run_all_on},
            ),
            "changes_digest": changes_digest,
        }
    return proofs


def inventory_errors(report: dict, recipe: dict, fixture: str, changed_paths: list[str]) -> list[str]:
    required = {
        0: ["scripts", "tier-a-paths", "credential-literals", "recipe-selectors", "test-guards"],
        3: ["daemon", "vet", "lint", "build", "test"],
        4: ["scripts", "vocabulary"],
        11: ["convergence", "run"],
    }
    commands = [c if isinstance(c, list) else c["argv"] for c in recipe["commands"]]
    errors: list[str] = []
    for ordinal, steps_tail in required.items():
        suffix = ["bash", "scripts/check.sh", *steps_tail]
        if len(commands) <= ordinal or commands[ordinal][-len(suffix):] != suffix:
            errors.append(f"workload_changed:{ordinal}")
    if len(commands) != 12:
        return errors + ["command_count_changed"]
    failed = fixture == "failing-daemon"
    recorded = report.get("steps") or []
    if [s["argv"] for s in recorded] != commands[:4 if failed else 12]:
        errors.append("recorded_commands_differ_from_recipe")
    exp_skips = expected_skip_proofs(recipe, changed_paths)
    checks = report.get("checks") or []
    for ordinal, step in enumerate(recorded):
        skip_proof = step.get("not_applicable")
        if ordinal in exp_skips:
            if skip_proof != exp_skips[ordinal]:
                errors.append(f"skip_proof_digest_mismatch:{ordinal}")
            continue
        if skip_proof is not None:
            errors.append(f"unexpected_skip_proof:{ordinal}")
            continue
        if step.get("isolation_class") != "cordoned_host_process" or step.get("execution_host_id") != "daemon":
            errors.append(f"unexpected_placement:{ordinal}")
        runs = [c for c in checks if not c.get("is_base") and c.get("argv") == step.get("argv")]
        if len(runs) != 1 or runs[0].get("exit_code") != step.get("exit_code") or runs[0].get("ended_by") != "exited":
            errors.append(f"missing_or_inconsistent_run:{ordinal}")
    base = [c for c in checks if c.get("is_base")]
    if failed:
        if len(base) != 1 or base[0].get("argv") != commands[3] or base[0].get("exit_code") != 0:
            errors.append("wrong_base_run")
        elif any(c["end_offset_sec"] > base[0]["start_offset_sec"] for c in checks if not c.get("is_base")):
            errors.append("base_started_before_drain")
    elif base or len(checks) != len(report.get("applicable_ordinals") or []):
        errors.append("unexpected_extra_run")
    return errors


def parse_rfc3339(ts: str | None) -> datetime | None:
    if not isinstance(ts, str) or not ts:
        return None
    try:
        fmt = "%Y-%m-%dT%H:%M:%S" + (".%f" if "." in ts else "") + "%z"
        return datetime.strptime(ts, fmt)
    except ValueError:
        return None


def daemon_check(report: dict) -> dict:
    return next((c for c in report["checks"] if not c["is_base"] and "daemon" in c["argv"]), {})


def engine_activity(check: dict) -> str:
    packages = {"engine": [], "integration": []}
    for line in check.get("package_results", []):
        status, path, elapsed = line.split()
        name = path.rsplit("/", 1)[-1]
        if status == "ok" and name in packages:
            packages[name].append(elapsed)
    if not all(packages.values()):
        return "missing"
    if "(cached)" in packages["engine"] or "(cached)" in packages["integration"]:
        return "reused"
    return "executed"


def validate_trial_report(
    report: dict,
    *,
    fixture: str,
    cache_mode: str,
    max_places: int,
    expected_base_sha: str,
    expected_head_sha: str,
    expected_recipe_digest: str,
    head_recipe_digest: str,
    fresh_change: bool = False,
) -> list[str]:
    errs: list[str] = []
    if not report.get("invocation_id"):
        errs.append("missing_invocation_id")
    if report.get("admission_ended") is not True:
        errs.append("admission_not_ended")
    if report.get("evidence_invocation_match") is not True:
        errs.append("evidence_invocation_mismatch")
    if not SHA256_DIGEST_RE.fullmatch(str(report.get("report_artifact_digest") or "")):
        errs.append("missing_or_invalid_report_artifact_digest")
    if not SHA256_DIGEST_RE.fullmatch(str(report.get("transcript_artifact_digest") or "")):
        errs.append("missing_or_invalid_transcript_artifact_digest")
    if (report.get("transcript_bytes") or 0) <= 0:
        errs.append("empty_transcript_artifact")

    if report.get("base_sha") != expected_base_sha:
        errs.append("base_sha_mismatch")
    if report.get("head_sha") != expected_head_sha:
        errs.append("head_sha_mismatch")
    if report.get("recipe_digest") != expected_recipe_digest:
        errs.append("recipe_digest_mismatch")
    if fixture == "full-recipe" and report.get("recipe_digest") == head_recipe_digest:
        errs.append("full_recipe_loaded_from_head")

    expected_milestone_kind = "verification_failed" if fixture == "failing-daemon" else "verification_passed"
    if report.get("milestone_kind") != expected_milestone_kind:
        errs.append(f"milestone_kind_mismatch:{report.get('milestone_kind')}")
    m_start = parse_rfc3339(report.get("milestone_started_at"))
    m_end = parse_rfc3339(report.get("milestone_ended_at"))
    m_elapsed = report.get("milestone_elapsed_sec")
    t_elapsed = report.get("total_elapsed_sec")
    pre_sec = report.get("pre_milestone_sec")
    post_sec = report.get("post_milestone_sec")
    if m_start is None or m_end is None or m_end < m_start:
        errs.append("invalid_milestone_timestamps")
    elif isinstance(m_elapsed, (int, float)) and abs((m_end - m_start).total_seconds() - m_elapsed) > 0.000001:
        errs.append("milestone_duration_mismatch")
    if not isinstance(m_elapsed, (int, float)) or m_elapsed <= 0:
        errs.append("invalid_milestone_duration")
    if not isinstance(t_elapsed, (int, float)) or t_elapsed <= 0:
        errs.append("invalid_total_duration")
    elif isinstance(m_elapsed, (int, float)) and t_elapsed + 0.05 < m_elapsed:
        errs.append("total_shorter_than_milestone")
    if not isinstance(pre_sec, (int, float)) or pre_sec < -0.05:
        errs.append("invalid_pre_milestone_sec")
    if not isinstance(post_sec, (int, float)) or post_sec < 0:
        errs.append("invalid_post_milestone_sec")

    expected_places = 1 if max_places == 1 else 2
    if report.get("admitted_places") != expected_places:
        errs.append(f"admitted_places_mismatch:{report.get('admitted_places')}!={expected_places}")
    if report.get("admitted_host") != "daemon" or not SHA256_DIGEST_RE.fullmatch(str(report.get("admitted_config_digest"))):
        errs.append("invalid_host_binding")
    if report.get("peak_concurrent_checks") != expected_places:
        errs.append("unexpected_check_concurrency")
    if report.get("stall_count") or report.get("timeout_count") or report.get("recover_hit_calls"):
        errs.append("interrupted_or_recovered")

    applicable = report.get("applicable_ordinals") or []
    skipped = report.get("skipped_ordinals") or []
    steps = report.get("steps") or []
    checks = report.get("checks") or []
    if len({c["run_id"] for c in checks}) != len(checks) or report.get("release_calls") != len(checks):
        errs.append("check_identity_or_release_mismatch")

    if report.get("verification_commands_count") != len(steps):
        errs.append("verification_commands_count_mismatch")

    daemon_checks = [c for c in checks if not c.get("is_base") and "daemon" in (c.get("argv") or [])]
    if fixture == "daemon-only":
        if report.get("outcome") != "passed":
            errs.append(f"unexpected_outcome:{report.get('outcome')}")
        if applicable != [0, 3, 4, 11]:
            errs.append(f"unexpected_applicable:{applicable}")
        if skipped != [1, 2, 5, 6, 7, 8, 9, 10]:
            errs.append(f"unexpected_skipped:{skipped}")
        if len(steps) != 12:
            errs.append("unexpected_step_count")
    elif fixture == "full-recipe":
        if report.get("outcome") != "passed":
            errs.append(f"unexpected_outcome:{report.get('outcome')}")
        if applicable != list(range(12)) or skipped != []:
            errs.append("unexpected_full_recipe_coverage")
        if len(steps) != 12:
            errs.append("unexpected_step_count")
    elif fixture == "failing-daemon":
        if report.get("outcome") != "failed":
            errs.append(f"unexpected_outcome:{report.get('outcome')}")
        if applicable != [0, 3] or skipped != [1, 2] or len(steps) != 4:
            errs.append(f"unexpected_failing_ordinals:{applicable}:{skipped}")
        else:
            if steps[0].get("exit_code") != 0 or steps[0].get("not_applicable") is not None:
                errs.append("failing_fixture_step0_not_clean")
            if (steps[3].get("exit_code") or 0) <= 0 or steps[3].get("not_applicable") is not None:
                errs.append("failing_fixture_daemon_step_did_not_fail")
        base_comp = report.get("base_comparison")
        if not isinstance(base_comp, dict) or base_comp.get("outcome") != "passed":
            errs.append("missing_or_non_passing_base_comparison")
        else:
            if base_comp.get("base_sha") != expected_base_sha or base_comp.get("head_sha") != expected_head_sha:
                errs.append("base_comparison_sha_mismatch")
            if not SHA256_DIGEST_RE.fullmatch(str(base_comp.get("artifact_digest") or "")):
                errs.append("missing_or_invalid_base_comparison_digest")
        if not daemon_checks or (daemon_checks[0].get("failed_pkgs") or 0) <= 0:
            errs.append("missing_daemon_failure_pkg_activity")
        elif daemon_checks[0].get("failed_tests") != ["--- FAIL: TestOfferOperatorFeedbackRetrySkipsStoppedTask"]:
            errs.append("unexpected_daemon_failure")
        base_checks = [c for c in checks if c.get("is_base")]
        if not base_checks or ((base_checks[0].get("executed_pkgs") or 0) + (base_checks[0].get("cached_pkgs") or 0)) <= 0:
            errs.append("missing_base_go_test_activity")

    if fixture in ("daemon-only", "full-recipe"):
        for idx in applicable:
            if idx >= len(steps) or steps[idx].get("exit_code") != 0 or steps[idx].get("not_applicable") is not None:
                errs.append(f"applicable_step_not_clean:{idx}")
        for idx in skipped:
            if idx >= len(steps) or steps[idx].get("not_applicable") is None:
                errs.append(f"skipped_step_missing_proof:{idx}")
        if not daemon_checks:
            errs.append("missing_daemon_check_record")
        else:
            dc = daemon_checks[0]
            exec_pkgs = dc.get("executed_pkgs") or 0
            cached_pkgs = dc.get("cached_pkgs") or 0
            if not exec_pkgs + cached_pkgs or len(dc.get("package_results", [])) != exec_pkgs + cached_pkgs:
                errs.append("incomplete_go_package_results")
            if exec_pkgs <= 0:
                errs.append("no_executed_go_test_packages")
            activity = engine_activity(dc)
            if activity == "missing" or (fresh_change and activity != "executed"):
                errs.append("missing_or_reused_change_tests")
            if cache_mode == "uncached-tests" and cached_pkgs != 0:
                errs.append("cached_packages_in_uncached_control")
        conv_checks = [c for c in checks if not c.get("is_base") and (c.get("argv") or [])[-2:] == ["convergence", "run"]]
        if not conv_checks or (conv_checks[0].get("swift_executed_tests") or 0) <= 0:
            errs.append("no_convergence_swift_test_activity")
        if fixture == "full-recipe":
            app_test_checks = [c for c in checks if not c.get("is_base") and (c.get("argv") or [])[-2:] == ["app", "test"]]
            if not app_test_checks or (app_test_checks[0].get("swift_executed_tests") or 0) <= 0:
                errs.append("no_app_swift_test_activity")

    return errs


def run_single_trial(
    *,
    label: str,
    side: PreparedSide,
    fixture: str,
    cache_mode: str,
    max_places: int,
    claude_cli: str,
    claude_name: str,
    claude_sha: str,
    out_file: Path,
    out_root: Path,
    temp_root: Path,
    gocache_dir: Path,
    slot_dir: Path,
    full_patch_file: Path,
    test_patch_file: Path,
    keep_work: bool,
    reverse: bool = False,
    fresh_change: bool = False,
) -> dict:
    gid = os.getgid()
    work_dir = Path(tempfile.mkdtemp(dir=temp_root, prefix="trial-")).resolve()
    os.chown(work_dir, -1, gid)
    cleanup_sec = 0.0
    copied_cache = False
    try:
        f0 = time.monotonic()
        fixture_repo = work_dir / "fixture-repo"
        base_sha = populate_fixture_repo(side.src_dir, fixture_repo, full_patch_file, reverse=reverse)
        head_sha, changes, patch_sha = apply_fixture_edit(
            fixture_repo, base_sha, fixture, full_patch_file, test_patch_file, reverse=reverse
        )
        base_recipe_bytes = run_git_bytes(["show", f"{base_sha}:{FULL_RECIPE_CONTROL_PATH}"], cwd=fixture_repo)
        head_recipe_bytes = run_git_bytes(["show", f"{head_sha}:{FULL_RECIPE_CONTROL_PATH}"], cwd=fixture_repo)
        expected_recipe_digest = "sha256:" + sha256_bytes(base_recipe_bytes)
        head_recipe_digest = "sha256:" + sha256_bytes(head_recipe_bytes)
        if fixture == "full-recipe":
            if head_recipe_bytes != base_recipe_bytes + b"\n" or head_recipe_digest == expected_recipe_digest:
                raise RuntimeError("full-recipe control failed to diverge head recipe digest from base")
        elif head_recipe_digest != expected_recipe_digest:
            raise RuntimeError("non-full fixture unexpectedly modified base recipe")
        fixture_setup_sec = time.monotonic() - f0

        changes_path = work_dir / "changes.json"
        changes_path.write_text(json.dumps(changes, indent=2) + "\n", encoding="utf-8")

        state_dir = work_dir / "s"
        projects_dir = work_dir / "p"
        projects_dir.mkdir(parents=True, exist_ok=True)
        report_json = work_dir / "bench_report.json"

        copy_sec = 0.0
        if fresh_change:
            if gocache_dir.exists() or gocache_dir.is_symlink():
                raise RuntimeError("fresh-change cache already exists")
            copy_start = time.monotonic()
            run_cmd(["/bin/cp", "-cR", str(temp_root / "pre-change"), str(gocache_dir)])
            copied_cache = True
            copy_sec = time.monotonic() - copy_start
        cache_state = resolve_cache_state(cache_mode, gocache_dir)
        load_before = list(os.getloadavg())
        pressure_before = memory_pressure_level()
        fp = host_fingerprint(claude_name, claude_sha)
        runs_root = str(state_dir / "cordon-runs")
        slot_root = str(slot_dir)

        competing_pids_by_cat: dict[str, set[int]] = {}
        ignored_orphan_pids: set[int] = set()
        system_peaks: dict[str, float] = {}
        orphan_peak = 0.0
        sampling_errors: list[str] = []

        def record_sample(st: dict) -> None:
            nonlocal orphan_peak
            orphan_peak = max(orphan_peak, st["orphan_peak_cpu_pct"])
            for name, cpu in st["system_cpu"].items():
                system_peaks[name] = max(system_peaks.get(name, 0.0), cpu)
            for pid, category in st["competing"]:
                competing_pids_by_cat.setdefault(category, set()).add(pid)
            ignored_orphan_pids.update(st["ignored_orphans"])

        try:
            record_sample(sample_process_tree(-1, runs_root, slot_root))
        except Exception as err:
            sampling_errors.append(type(err).__name__)

        cmd = [
            str(side.bin_path),
            "-state-dir", str(state_dir),
            "-checkout-dir", str(fixture_repo),
            "-projects-dir", str(projects_dir),
            "-claude-cli", claude_cli,
            "-claude-sha256", claude_sha,
            "-base-sha", base_sha,
            "-head-sha", head_sha,
            "-changes-json", str(changes_path),
            "-max-places", str(max_places),
            "-cache-mode", cache_mode,
            "-out-json", str(report_json),
        ]

        rusage_before = resource.getrusage(resource.RUSAGE_CHILDREN)
        wall_start = time.monotonic()
        proc = subprocess.Popen(cmd, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

        load_samples: list[float] = []
        pressure_samples: list[int] = []
        peak_rss_mib = 0.0
        peak_cpu_pct = 0.0
        stop_event = threading.Event()

        def monitor() -> None:
            nonlocal peak_rss_mib, peak_cpu_pct
            while True:
                try:
                    la = os.getloadavg()
                    load_samples.append(round(la[0], 3))
                    pressure_samples.append(memory_pressure_level())
                    st = sample_process_tree(proc.pid, runs_root, slot_root)
                    if st["rss_mib"] > peak_rss_mib:
                        peak_rss_mib = st["rss_mib"]
                    if st["cpu_pct"] > peak_cpu_pct:
                        peak_cpu_pct = st["cpu_pct"]
                    record_sample(st)
                except Exception as err:
                    sampling_errors.append(type(err).__name__)
                if stop_event.wait(2.0):
                    break

        mon_thread = threading.Thread(target=monitor, daemon=True)
        mon_thread.start()
        proc.wait()
        stop_event.set()
        mon_thread.join()
        wall_sec = time.monotonic() - wall_start
        rusage_after = resource.getrusage(resource.RUSAGE_CHILDREN)

        load_after = list(os.getloadavg())
        pressure_after = memory_pressure_level()

        validation_errors: list[str] = []
        payload: dict | None = None
        if proc.returncode != 0:
            validation_errors.append(f"harness_exit_{proc.returncode}")
        elif not report_json.is_file():
            validation_errors.append("missing_harness_report")
        else:
            payload = json.loads(report_json.read_text(encoding="utf-8"))
            changed_rel_paths = [c["path"] for c in changes]
            validation_errors.extend(
                inventory_errors(payload["report"], json.loads(base_recipe_bytes), fixture, changed_rel_paths)
            )
            validation_errors.extend(
                validate_trial_report(
                    payload["report"],
                    fixture=fixture,
                    cache_mode=cache_mode,
                    max_places=max_places,
                    expected_base_sha=base_sha,
                    expected_head_sha=head_sha,
                    expected_recipe_digest=expected_recipe_digest,
                    head_recipe_digest=head_recipe_digest,
                    fresh_change=fresh_change,
                )
            )

        ncpu = fp["ncpu"]
        max_load_1m = max([load_before[0], load_after[0]] + load_samples)
        competing_categories = sorted(competing_pids_by_cat.keys())
        competing_category_counts = {cat: len(pids) for cat, pids in sorted(competing_pids_by_cat.items())}
        shared = bool(competing_categories) or (load_before[0] > ncpu)
        valid = (not sampling_errors) and (not validation_errors)
    finally:
        if copied_cache:
            gocache_dir.rename(work_dir / "used-cache")
        if not keep_work:
            c0 = time.monotonic()
            safe_rmtree(work_dir, temp_root)
            cleanup_sec = time.monotonic() - c0

    result = {
        "schema": "freeside-cordoned-verify-bench/v2",
        "label": label,
        "source_sha": side.sha,
        "source_object_type": side.obj_type,
        "fixture": fixture,
        "fixture_commit": FIXTURE_COMMIT,
        "fixture_patch_sha256": patch_sha,
        "cache_mode": cache_mode,
        "cache_state": cache_state,
        "fresh_change": fresh_change,
        "reverse_patch": reverse,
        "cache_copy_sec": round(copy_sec, 3),
        "private_cache_isolated": True,
        "max_places_requested": max_places,
        "valid": valid,
        "shared": shared,
        "sampling_errors": sampling_errors,
        "validation_errors": validation_errors,
        "build_sec": round(side.build_sec, 3),
        "fixture_setup_sec": round(fixture_setup_sec, 3),
        "cleanup_sec": round(cleanup_sec, 3),
        "process_wall_sec": round(wall_sec, 3),
        "full_proof_ms": round(payload["full_proof_ms"], 3) if payload else None,
        "check_phases": payload.get("check_phases") if payload else {},
        "cpu_user_sec": round(rusage_after.ru_utime - rusage_before.ru_utime, 3),
        "cpu_sys_sec": round(rusage_after.ru_stime - rusage_before.ru_stime, 3),
        "peak_tree_rss_mib": round(peak_rss_mib, 2),
        "peak_tree_cpu_pct": round(peak_cpu_pct, 2),
        "load_before": [round(x, 3) for x in load_before],
        "load_after": [round(x, 3) for x in load_after],
        "load_1m_samples": load_samples,
        "load_1m_max": round(max_load_1m, 3),
        "memory_pressure_before": pressure_before,
        "memory_pressure_after": pressure_after,
        "memory_pressure_peak": max([pressure_before, pressure_after] + pressure_samples),
        "competing_categories": competing_categories,
        "competing_category_counts": competing_category_counts,
        "ignored_idle_orphan_test_count": len(ignored_orphan_pids),
        "idle_orphan_peak_cpu_pct": orphan_peak,
        "system_service_peak_cpu_pct": system_peaks,
        "fingerprint": fp,
        "report": payload["report"] if payload else None,
    }
    write_json_exclusive(out_file, out_root, result)
    return result


def print_trial_summary(res: dict) -> None:
    rep = res.get("report")
    if not rep:
        print(
            f"[{res['label']}] valid={res['valid']} shared={res['shared']} "
            f"cache_state={res['cache_state']} validation_errors={res['validation_errors']} "
            f"sampling_errors={res['sampling_errors']}",
            flush=True,
        )
        return
    print(
        f"[{res['label']}] valid={res['valid']} shared={res['shared']} cache_state={res['cache_state']} "
        f"outcome={rep['outcome']} milestone={rep['milestone_elapsed_sec']:.2f}s "
        f"total={rep['total_elapsed_sec']:.2f}s pre={rep['pre_milestone_sec']:.2f}s "
        f"post={rep['post_milestone_sec']:.2f}s release={rep['release_sec']:.2f}s "
        f"places={rep['admitted_places']} peak_conc={rep['peak_concurrent_checks']} "
        f"overlap={rep['overlap_sec']:.2f}s slot_waits={rep['slot_wait_count']} "
        f"timeouts={rep['timeout_count']} stalls={rep['stall_count']} "
        f"rss={res['peak_tree_rss_mib']:.1f}MiB load_max={res['load_1m_max']:.2f} "
        f"competing={res['competing_categories']} orphans={res['ignored_idle_orphan_test_count']}",
        flush=True,
    )
    phases = res.get("check_phases") or {}
    for chk in rep["checks"]:
        ph = phases.get(chk["run_id"]) or {}
        gate_probe = chk["duration_sec"] - ph.get("backend_total_sec", chk["duration_sec"])
        phase_str = ""
        if ph:
            phase_str = (
                f" [gate_probe={gate_probe:.2f}s be_probe_claim={ph.get('backend_prejob_and_claim_sec', 0):.2f}s "
                f"seed_copy={ph.get('workspace_seed_copy_sec', 0):.2f}s exec={ph.get('supervise_and_exec_sec', 0):.2f}s]"
            )
        print(
            f"  check {chk['run_id']} exit={chk['exit_code']} dur={chk['duration_sec']:.2f}s "
            f"[{chk['start_offset_sec']:.2f}s..{chk['end_offset_sec']:.2f}s]{phase_str} "
            f"exec_pkgs={chk['executed_pkgs']} cached_pkgs={chk['cached_pkgs']} "
            f"swift_tests={chk['swift_executed_tests']} slot_waits={chk['slot_wait_events']}",
            flush=True,
        )


def summarize_side(trials: list[dict]) -> dict:
    included = [t for t in trials if t.get("valid") and not t.get("shared") and t.get("report")]
    excluded_shared = sum(1 for t in trials if t.get("shared"))
    excluded_invalid = sum(1 for t in trials if not t.get("valid"))
    milestones = [t["report"]["milestone_elapsed_sec"] for t in included]
    totals = [t["report"]["total_elapsed_sec"] for t in included]
    activity = {"executed": [], "reused": [], "missing": []}
    for trial in included:
        report = trial["report"]
        daemon = daemon_check(report)
        activity[engine_activity(daemon)].append(round(report["milestone_elapsed_sec"], 3))
    return {
        "total_count": len(trials),
        "valid_unshared_count": len(included),
        "excluded_shared_count": excluded_shared,
        "excluded_invalid_count": excluded_invalid,
        "milestone_sec": [round(x, 3) for x in milestones],
        "milestone_sec_by_engine_and_integration_activity": activity,
        "milestone_median": round(statistics.median(milestones), 3) if milestones else None,
        "milestone_min": round(min(milestones), 3) if milestones else None,
        "milestone_max": round(max(milestones), 3) if milestones else None,
        "total_sec": [round(x, 3) for x in totals],
        "total_median": round(statistics.median(totals), 3) if totals else None,
    }


def check_comparison_compatibility(trials_a: list[dict], trials_b: list[dict]) -> list[str]:
    mismatches: list[str] = []
    valid_a = [t for t in trials_a if t.get("valid") and not t.get("shared") and t.get("report")]
    valid_b = [t for t in trials_b if t.get("valid") and not t.get("shared") and t.get("report")]
    if not valid_a:
        mismatches.append("side_a_has_no_valid_unshared_trials")
    if not valid_b:
        mismatches.append("side_b_has_no_valid_unshared_trials")
    if mismatches:
        return mismatches

    ref = valid_a[0]
    ref_fp = ref.get("fingerprint") or {}
    ref_places = (ref.get("report") or {}).get("admitted_places")

    def packages(trial: dict) -> Counter:
        return Counter(result.split()[1] for result in daemon_check(trial["report"]).get("package_results", []))

    expected_packages = packages(ref)
    for side_name, group in (("a", valid_a), ("b", valid_b)):
        side_sha = group[0].get("source_sha")
        for trial in group:
            if trial.get("fresh_change") and engine_activity(daemon_check(trial["report"])) != "executed":
                mismatches.append(f"missing_or_reused_change_tests:{side_name}")
            if not expected_packages or packages(trial) != expected_packages:
                mismatches.append(f"package_inventory_mismatch:{side_name}")
            if trial.get("source_sha") != side_sha:
                mismatches.append(f"source_sha_mismatch_within_side:{side_name}")
            if trial.get("cache_mode") == "warm" and trial.get("cache_state") != "warm":
                mismatches.append(f"unwarmed_private_cache_in_warm_comparison:{side_name}")
            if trial.get("cache_mode") == "uncached-tests" and trial.get("cache_state") != "uncached-tests-warm":
                mismatches.append(f"unwarmed_private_cache_in_uncached_comparison:{side_name}")
            fp = trial.get("fingerprint") or {}
            for field in FINGERPRINT_MATCH_FIELDS:
                if field not in fp or fp[field] != ref_fp.get(field):
                    mismatches.append(f"fingerprint_mismatch:{side_name}:{field}")
            for field in WORKLOAD_MATCH_FIELDS:
                if field not in trial or trial[field] != ref.get(field):
                    mismatches.append(f"workload_mismatch:{side_name}:{field}")
            places = (trial.get("report") or {}).get("admitted_places")
            if places != ref_places:
                mismatches.append(f"admitted_places_mismatch:{side_name}:{places}!={ref_places}")
    return sorted(set(mismatches))


def check_out_dir(out_dir: Path) -> Path:
    resolved = out_dir.resolve()
    repo_resolved = REPO_ROOT.resolve()
    if resolved == repo_resolved or repo_resolved in resolved.parents:
        raise SystemExit(f"refusing --out inside repository checkout: {resolved}")
    if resolved.exists():
        if not resolved.is_dir():
            raise SystemExit(f"--out exists and is not a directory: {resolved}")
        if any(resolved.iterdir()):
            raise SystemExit(f"refusing non-empty --out directory: {resolved}")
    else:
        resolved.mkdir(parents=True, exist_ok=True)
    return resolved


def load_trial_dir(dir_path: Path) -> list[dict]:
    if not dir_path.is_dir():
        raise SystemExit(f"trial directory does not exist: {dir_path}")
    return [
        json.loads(p.read_text(encoding="utf-8"))
        for p in sorted(dir_path.glob("*.json"))
        if p.name not in ("summary.json", "warmup.json")
    ]


def cool_down() -> None:
    load = os.getloadavg()[0]
    cores = os.cpu_count() or 1
    if load > cores * 2 / 3:
        delay = min(140, math.ceil(60 * math.log(load / (cores * 0.4))))
        print(f"Cooling down {delay}s from load {load:.2f} between trials", flush=True)
        time.sleep(delay)


def run_campaign_warmup(side: PreparedSide, **kwargs) -> dict:
    warmup = run_single_trial(
        label="warmup", side=side, out_file=kwargs["out_root"] / "warmup.json", **kwargs
    )
    print_trial_summary(warmup)
    if not warmup["valid"] or not cache_is_populated(kwargs["gocache_dir"]):
        raise RuntimeError(
            f"campaign warm-up failed to populate private cache (valid={warmup['valid']}, "
            f"errors={warmup['validation_errors']})"
        )
    rep = warmup.get("report") or {}
    return {
        "valid": warmup["valid"],
        "shared": warmup["shared"],
        "cache_state": warmup["cache_state"],
        "milestone_elapsed_sec": rep.get("milestone_elapsed_sec"),
    }


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="cmd", required=True)

    def add_common(p: argparse.ArgumentParser) -> None:
        p.add_argument("--out", type=Path, required=True)
        p.add_argument("--fixture", default="daemon-only", choices=("daemon-only", "failing-daemon", "full-recipe"))
        p.add_argument("--cache-mode", default="warm", choices=("warm", "cold", "uncached-tests"))
        p.add_argument("--places", type=int, default=0, choices=(0, 1, 2))
        p.add_argument("--claude-cli", default=None)
        p.add_argument("--keep-work", action="store_true")

    p_run = sub.add_parser("run")
    add_common(p_run)
    p_run.add_argument("--source", required=True)
    p_run.add_argument("--runs", type=int, default=1)
    p_run.add_argument("--label", default="trial")
    p_run.add_argument("--warmup", action="store_true")

    p_cal = sub.add_parser("calibrate")
    add_common(p_cal)
    p_cal.add_argument("--source", required=True)
    p_cal.add_argument("--rounds", type=int, default=3)
    p_cal.add_argument("--fresh-change", action="store_true")

    p_ab = sub.add_parser("interleave")
    add_common(p_ab)
    p_ab.add_argument("--base", required=True)
    p_ab.add_argument("--head", required=True)
    p_ab.add_argument("--rounds", type=int, default=3)
    p_ab.add_argument("--fresh-change", action="store_true")

    p_cmp = sub.add_parser("compare")
    p_cmp.add_argument("dir_a", type=Path)
    p_cmp.add_argument("dir_b", type=Path)

    args = parser.parse_args(argv)
    if args.cmd == "compare":
        trials_a = load_trial_dir(args.dir_a)
        trials_b = load_trial_dir(args.dir_b)
        mismatches = check_comparison_compatibility(trials_a, trials_b)
        sa, sb = summarize_side(trials_a), summarize_side(trials_b)
        delta = None
        if not mismatches and sa["milestone_median"] is not None and sb["milestone_median"] is not None:
            delta = round(sb["milestone_median"] - sa["milestone_median"], 3)
        print(json.dumps({"a": sa, "b": sb, "delta_sec": delta, "refusal_reasons": mismatches}, indent=2))
        return 3 if mismatches else 0

    if args.cmd == "run":
        if args.runs < 1:
            raise SystemExit("--runs must be >= 1")
        validate_label(args.label)
    else:
        if args.fresh_change and (args.cache_mode != "warm" or args.fixture != "daemon-only"):
            parser.error("--fresh-change requires the warm daemon-only workload")
        if args.rounds < 1:
            raise SystemExit("--rounds must be >= 1")

    out_dir = check_out_dir(args.out)
    claude_cli, claude_name, claude_sha = resolve_claude_cli(args.claude_cli)
    gid = os.getgid()
    temp_root = Path(tempfile.mkdtemp(dir="/private/tmp", prefix="fb-", suffix=".noindex")).resolve()

    try:
        os.chown(temp_root, -1, gid)
        gocache_dir = make_private_dir(temp_root / "g", gid)
        slot_dir = make_private_dir(temp_root / "d", gid)
        if len(str(slot_dir)) > MAX_SLOT_DIR_LEN:
            raise SystemExit(f"slot directory path too long: {len(str(slot_dir))}")
        full_patch_file, test_patch_file = extract_fixture_patches(REPO_ROOT, temp_root)
        common_trial_kwargs = {
            "fixture": args.fixture,
            "cache_mode": args.cache_mode,
            "max_places": args.places,
            "claude_cli": claude_cli,
            "claude_name": claude_name,
            "claude_sha": claude_sha,
            "out_root": out_dir,
            "temp_root": temp_root,
            "gocache_dir": gocache_dir,
            "slot_dir": slot_dir,
            "full_patch_file": full_patch_file,
            "test_patch_file": test_patch_file,
            "keep_work": args.keep_work,
        }

        if args.cmd == "run":
            side = prepare_side(args.source, "run", temp_root, gocache_dir, slot_dir)
            warmup_meta = None
            if args.warmup and args.cache_mode in ("warm", "uncached-tests"):
                warmup_meta = run_campaign_warmup(side, **common_trial_kwargs)
            trials = []
            for i in range(1, args.runs + 1):
                cool_down()
                res = run_single_trial(
                    label=f"{args.label}-{i:02d}",
                    side=side,
                    out_file=out_dir / f"{args.label}-{i:02d}.json",
                    **common_trial_kwargs,
                )
                print_trial_summary(res)
                trials.append(res)
            summary = summarize_side(trials)
            if warmup_meta is not None:
                summary["warmup"] = warmup_meta
            write_json_exclusive(out_dir / "summary.json", out_dir, summary)
            print("SUMMARY:", json.dumps(summary))
            return 0 if summary["valid_unshared_count"] > 0 and summary["excluded_invalid_count"] == 0 else 1

        base_spec = args.source if args.cmd == "calibrate" else args.base
        head_spec = args.source if args.cmd == "calibrate" else args.head
        side_a = prepare_side(base_spec, "a", temp_root, gocache_dir, slot_dir)
        side_b = side_a if args.cmd == "calibrate" else prepare_side(head_spec, "b", temp_root, gocache_dir, slot_dir)

        warmup_meta = None
        if args.cache_mode in ("warm", "uncached-tests"):
            warmup_meta = run_campaign_warmup(side_a, reverse=args.fresh_change, **common_trial_kwargs)
            if args.fresh_change:
                gocache_dir.rename(temp_root / "pre-change")

        trials_a: list[dict] = []
        trials_b: list[dict] = []
        for r in range(1, args.rounds + 1):
            for side_tag, side_obj in (("a", side_a), ("b", side_b)):
                cool_down()
                res = run_single_trial(
                    label=f"r{r:02d}-{side_tag}",
                    side=side_obj,
                    out_file=out_dir / side_tag / f"r{r:02d}-{side_tag}.json",
                    fresh_change=args.fresh_change,
                    **common_trial_kwargs,
                )
                print_trial_summary(res)
                (trials_a if side_tag == "a" else trials_b).append(res)

        mismatches = check_comparison_compatibility(trials_a, trials_b)
        sa, sb = summarize_side(trials_a), summarize_side(trials_b)
        summary: dict = {
            "mode": args.cmd,
            "fixture": args.fixture,
            "cache_mode": args.cache_mode,
            "a": sa,
            "b": sb,
            "refusal_reasons": mismatches,
        }
        if warmup_meta is not None:
            summary["warmup"] = warmup_meta
        if not mismatches and sa["milestone_median"] is not None and sb["milestone_median"] is not None:
            summary["delta_sec"] = round(sb["milestone_median"] - sa["milestone_median"], 3)
        write_json_exclusive(out_dir / "summary.json", out_dir, summary)
        print("SUMMARY:", json.dumps(summary, indent=2))
        return 3 if mismatches else 0
    finally:
        if not args.keep_work:
            safe_rmtree(temp_root, temp_root)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
