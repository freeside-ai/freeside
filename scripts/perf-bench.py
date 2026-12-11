#!/usr/bin/env python3
import argparse
import csv
import hashlib
import io
import json
import math
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys

SCHEMA_VERSION = "perf-bench/v1"
DEFAULT_BENCHSTAT = "go run golang.org/x/perf/cmd/benchstat@v0.0.0-20261209194708-331cfee220ce"
DEFAULT_COUNT = 10
DEFAULT_ROUNDS = 10
DEFAULT_MAX_ROWS = 40
MIN_CONFIDENCE_SAMPLES = 6
LOAD_SAMPLE_INTERVAL_SECONDS = 5
OUTPUT_POLL_INTERVAL_SECONDS = 1
MUST_MATCH_FIELDS = (
    "os",
    "arch",
    "cpu",
    "go_version",
    "gomaxprocs",
    "ncpu",
    "cache_state",
    "count",
    "benchtime",
    "bench",
    "packages",
)
BENCHSTAT_CONFIG_KEYS = {
    "os": "goos",
    "arch": "goarch",
    "cpu": "cpu",
    "gomaxprocs": "/gomaxprocs",
}
BENCHMARK_LINE_RE = re.compile(r"^(Benchmark\S+)\s+[0-9]+\s+")
GOMAXPROCS_SUFFIX_RE = re.compile(r"-([1-9][0-9]*)$")


class UsageError(Exception):
    pass


class RunError(Exception):
    pass


class BenchArgumentParser(argparse.ArgumentParser):
    def error(self, message):
        raise UsageError(message)


def is_within(path, root):
    try:
        path.relative_to(root)
        return True
    except ValueError:
        return False


def validate_positive_int(value, flag):
    if value < 1:
        raise UsageError(f"{flag} must be a positive integer, got {value}")
    return value


def validate_positive_float(value, flag):
    if not math.isfinite(value) or value <= 0:
        raise UsageError(f"{flag} must be a positive finite number, got {value}")
    return value


def validate_checkout(raw_path):
    checkout = Path(raw_path).resolve()
    if not checkout.is_dir():
        raise UsageError(f"checkout is not a directory: {raw_path}")
    if not (checkout / "scripts" / "check.sh").is_file():
        raise UsageError(f"checkout lacks scripts/check.sh: {checkout}")
    if not (checkout / "daemon").is_dir():
        raise UsageError(f"checkout lacks daemon/: {checkout}")
    return checkout


def validate_out_dir(raw_path, checkouts):
    out = Path(raw_path)
    resolved = out.resolve()
    for checkout in checkouts:
        if is_within(resolved, checkout):
            raise UsageError(f"--out cannot be inside checkout {checkout}: {raw_path}")
    if out.exists() or out.is_symlink():
        if not out.is_dir():
            raise UsageError(f"--out exists and is not a directory: {raw_path}")
        if any(out.iterdir()):
            raise UsageError(f"--out exists and is not empty: {raw_path}")
    return resolved


def validate_pgo_file(raw_path):
    if raw_path is None:
        return None
    pgo = Path(raw_path).resolve()
    if not pgo.is_file():
        raise UsageError(f"PGO file does not exist: {raw_path}")
    return pgo


def sha256_file(path):
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        while True:
            chunk = handle.read(65536)
            if not chunk:
                break
            digest.update(chunk)
    return f"sha256:{digest.hexdigest()}"


def profile_binary_name(package):
    trimmed = package.rstrip("/")
    name = Path(trimmed).name if trimmed else ""
    if not name or name in (".", ".."):
        return "daemon"
    return name


def parse_bench_metadata(text):
    goos_values = set()
    goarch_values = set()
    cpu_values = set()
    procs_values = set()
    for raw_line in text.splitlines():
        line = raw_line.strip()
        if line.startswith("goos:"):
            value = line.split(":", 1)[1].strip()
            if value:
                goos_values.add(value)
        elif line.startswith("goarch:"):
            value = line.split(":", 1)[1].strip()
            if value:
                goarch_values.add(value)
        elif line.startswith("cpu:"):
            value = line.split(":", 1)[1].strip()
            if value:
                cpu_values.add(value)
        else:
            match = BENCHMARK_LINE_RE.match(raw_line)
            if match:
                bench_name = match.group(1)
                proc_match = GOMAXPROCS_SUFFIX_RE.search(bench_name)
                procs_values.add(int(proc_match.group(1)) if proc_match else 1)
    if not goos_values:
        raise RunError("benchmark output contains no goos: header")
    if len(goos_values) > 1:
        raise RunError(f"packages disagreed on goos: {sorted(goos_values)}")
    if not goarch_values:
        raise RunError("benchmark output contains no goarch: header")
    if len(goarch_values) > 1:
        raise RunError(f"packages disagreed on goarch: {sorted(goarch_values)}")
    if len(cpu_values) > 1:
        raise RunError(f"packages disagreed on cpu: {sorted(cpu_values)}")
    if not procs_values:
        raise RunError("benchmark output contains no Benchmark result lines")
    if len(procs_values) > 1:
        raise RunError(f"benchmark output disagreed on gomaxprocs: {sorted(procs_values)}")
    return {
        "os": next(iter(goos_values)),
        "arch": next(iter(goarch_values)),
        "cpu": next(iter(cpu_values)) if cpu_values else "unknown",
        "gomaxprocs": next(iter(procs_values)),
    }


def format_measure(value, ci):
    if not value:
        return ""
    try:
        numeric = float(value)
        formatted = f"{numeric:.6g}" if math.isfinite(numeric) else value
    except ValueError:
        formatted = value
    if ci:
        return f"{formatted} ± {ci}"
    return formatted


def parse_benchstat_csv(text):
    raw_rows = list(csv.reader(io.StringIO(text)))
    rows = []
    tables_seen = 0
    in_table = False
    current_unit = None
    current_pkg = None
    idx = 0
    total = len(raw_rows)
    while idx < total:
        row = raw_rows[idx]
        if not row or all(cell == "" for cell in row):
            in_table = False
            current_unit = None
            idx += 1
            continue
        if not in_table:
            if len(row) == 1 and ":" in row[0]:
                key, value = row[0].split(":", 1)
                if key.strip() == "pkg":
                    pkg_val = value.strip()
                    current_pkg = pkg_val if pkg_val else None
                idx += 1
                continue
            if row == ["", "base", "", "head", "", "", ""] and idx + 1 < total:
                header = raw_rows[idx + 1]
                if (
                    len(header) == 7
                    and header[0] == ""
                    and header[1] != ""
                    and header[1] == header[3]
                    and header[2] == "CI"
                    and header[4] == "CI"
                    and header[5] == "vs base"
                    and header[6] == "P"
                ):
                    current_unit = header[1]
                    in_table = True
                    tables_seen += 1
                    idx += 2
                    continue
            raise RunError(f"unexpected benchstat CSV layout at row {idx + 1}: {row!r}")
        if len(row) > 7 or not row[0]:
            raise RunError(f"unexpected benchstat CSV data row {idx + 1}: {row!r}")
        padded = row + [""] * (7 - len(row))
        name, base_val, base_ci, head_val, head_ci, delta, p_value = padded
        if name != "geomean":
            rows.append(
                {
                    "package": current_pkg,
                    "benchmark": name,
                    "unit": current_unit,
                    "base": format_measure(base_val, base_ci),
                    "head": format_measure(head_val, head_ci),
                    "delta": delta,
                    "p": p_value,
                }
            )
        idx += 1
    if tables_seen == 0 or not rows:
        raise RunError("benchstat CSV contained no benchmark rows")
    return rows


def git_fingerprint(checkout):
    sha_proc = subprocess.run(
        ["git", "-C", str(checkout), "rev-parse", "HEAD"],
        text=True,
        capture_output=True,
    )
    if sha_proc.returncode != 0:
        raise RunError(f"git rev-parse HEAD failed in {checkout}: {sha_proc.stderr.strip()}")
    status_proc = subprocess.run(
        ["git", "-C", str(checkout), "status", "--porcelain"],
        text=True,
        capture_output=True,
    )
    if status_proc.returncode != 0:
        raise RunError(f"git status --porcelain failed in {checkout}: {status_proc.stderr.strip()}")
    return sha_proc.stdout.strip(), bool(status_proc.stdout.strip())


def read_go_version(checkout):
    proc = subprocess.run(
        ["go", "-C", str(checkout / "daemon"), "env", "GOVERSION"],
        text=True,
        capture_output=True,
    )
    if proc.returncode != 0:
        raise RunError(f"go env GOVERSION failed in {checkout / 'daemon'}: {proc.stderr.strip()}")
    version = proc.stdout.strip()
    if not version:
        raise RunError(f"go env GOVERSION returned empty output in {checkout / 'daemon'}")
    return version


def run_check_sh(checkout, go_test_args, stdout_target, extra_env=None, sample_load=False):
    env = os.environ.copy()
    if extra_env:
        env.update(extra_env)
    cmd = ["bash", "scripts/check.sh", "daemon", "test", "--", *go_test_args]
    samples = []
    if not sample_load:
        result = subprocess.run(cmd, cwd=checkout, env=env, stdout=stdout_target, stderr=None)
        returncode = result.returncode
    else:
        initial_size = os.fstat(stdout_target.fileno()).st_size
        started = False
        with subprocess.Popen(cmd, cwd=checkout, env=env, stdout=stdout_target, stderr=None) as proc:
            while True:
                interval = LOAD_SAMPLE_INTERVAL_SECONDS if started else OUTPUT_POLL_INTERVAL_SECONDS
                try:
                    returncode = proc.wait(timeout=interval)
                    break
                except subprocess.TimeoutExpired:
                    if not started:
                        if os.fstat(stdout_target.fileno()).st_size > initial_size:
                            started = True
                            samples.append(os.getloadavg()[0])
                    else:
                        samples.append(os.getloadavg()[0])
    if returncode != 0:
        raise RunError(f"scripts/check.sh failed in {checkout} with exit code {returncode}")
    if sample_load:
        samples.append(os.getloadavg()[0])
    return samples


def warm_checkout(checkout, packages, pgo_path):
    args = ["-run", "^$", "-bench", "^$", "-p", "1"]
    if pgo_path is not None:
        args.append(f"-pgo={pgo_path}")
    args.extend(packages)
    run_check_sh(checkout, args, subprocess.DEVNULL)


def run_timed_pass(
    checkout,
    out_dir,
    bench,
    count,
    benchtime,
    pgo_path,
    packages,
    cpuprofile,
    exclusive=False,
):
    args = ["-run", "^$", "-bench", bench, "-benchmem", "-p", "1", "-count", str(count)]
    if benchtime is not None:
        args.extend(["-benchtime", benchtime])
    if pgo_path is not None:
        args.append(f"-pgo={pgo_path}")
    extra_env = None
    if cpuprofile:
        binary_path = out_dir / f"{profile_binary_name(packages[0])}.test"
        args.extend(["-cpuprofile", "cpu.pprof", "-outputdir", str(out_dir), "-o", str(binary_path)])
        extra_env = {"DAEMON_TEST_SANDBOX": "0"}
    args.extend(packages)
    mode = "x" if exclusive else "a"
    with (out_dir / "bench.txt").open(mode, encoding="utf-8") as handle:
        return run_check_sh(checkout, args, handle, extra_env=extra_env, sample_load=True)


def write_fingerprint(checkout, out_dir, bench, count, benchtime, packages, cache_state, pgo_label, load_samples):
    bench_text = (out_dir / "bench.txt").read_text(encoding="utf-8")
    meta = parse_bench_metadata(bench_text)
    git_sha, dirty = git_fingerprint(checkout)
    go_ver = read_go_version(checkout)
    ncpu = os.cpu_count()
    if ncpu is None:
        raise RunError("os.cpu_count() returned None")
    fingerprint = {
        "git_sha": git_sha,
        "dirty": dirty,
        "os": meta["os"],
        "arch": meta["arch"],
        "cpu": meta["cpu"],
        "go_version": go_ver,
        "gomaxprocs": meta["gomaxprocs"],
        "ncpu": ncpu,
        "load_1m": {
            "start": round(load_samples[0], 2),
            "end": round(load_samples[-1], 2),
            "max": round(max(load_samples), 2),
        },
        "cache_state": cache_state,
        "count": count,
        "benchtime": benchtime,
        "bench": bench,
        "packages": list(packages),
        "pgo": pgo_label,
    }
    fp_path = out_dir / "fingerprint.json"
    with fp_path.open("x", encoding="utf-8") as handle:
        json.dump(fingerprint, handle, indent=2)
        handle.write("\n")
    return fingerprint


def validate_fingerprint_schema(fp, path):
    missing = [field for field in (*MUST_MATCH_FIELDS, "load_1m") if field not in fp]
    if missing:
        raise RunError(f"fingerprint {path} is missing required fields: {', '.join(missing)}")
    load_1m = fp["load_1m"]
    if not isinstance(load_1m, dict) or not isinstance(load_1m.get("max"), (int, float)):
        raise RunError(f"fingerprint {path} has invalid load_1m.max")
    if not isinstance(fp["ncpu"], int) or fp["ncpu"] < 1:
        raise RunError(f"fingerprint {path} has invalid ncpu")
    if not isinstance(fp["count"], int) or fp["count"] < 1:
        raise RunError(f"fingerprint {path} has invalid count")


def load_compare_side(side_name, side_dir):
    fp_path = side_dir / "fingerprint.json"
    bench_path = side_dir / "bench.txt"
    reasons = []
    fp = None
    if not fp_path.is_file():
        reasons.append(f"missing fingerprint.json in {side_name} directory: {side_dir}")
    else:
        try:
            fp = json.loads(fp_path.read_text(encoding="utf-8"))
        except (OSError, ValueError) as error:
            raise RunError(f"cannot read {fp_path}: {error}") from error
        if not isinstance(fp, dict):
            raise RunError(f"invalid fingerprint in {fp_path}: expected JSON object")
        validate_fingerprint_schema(fp, fp_path)
    if not bench_path.is_file():
        reasons.append(f"missing bench.txt in {side_name} directory: {side_dir}")
    return fp, reasons


def evaluate_compare_gates(base_fp, head_fp, max_load, allow_mismatch, allow_load):
    reasons = []
    warnings = []
    mismatches = []
    for field in MUST_MATCH_FIELDS:
        base_val = base_fp.get(field)
        head_val = head_fp.get(field)
        if base_val != head_val:
            mismatches.append({"field": field, "base": base_val, "head": head_val})
            detail = f"fingerprint mismatch on {field}: base={base_val!r}, head={head_val!r}"
            if allow_mismatch:
                warnings.append(f"{detail} (overridden by --allow-mismatch)")
            else:
                reasons.append(detail)
    for side_name, fp in (("base", base_fp), ("head", head_fp)):
        limit = max_load if max_load is not None else float(fp["ncpu"])
        observed = float(fp["load_1m"]["max"])
        if observed > limit:
            detail = f"{side_name} max 1m load {observed:.2f} exceeds limit {limit:g}"
            if allow_load:
                warnings.append(f"{detail} (overridden by --allow-load)")
            else:
                reasons.append(detail)
    if base_fp["count"] < MIN_CONFIDENCE_SAMPLES or head_fp["count"] < MIN_CONFIDENCE_SAMPLES:
        warnings.append(
            f"sample count below {MIN_CONFIDENCE_SAMPLES} "
            f"(base={base_fp['count']}, head={head_fp['count']}); "
            "benchstat cannot compute 95% confidence intervals"
        )
    return reasons, warnings, mismatches


def run_benchstat(base_bench, head_bench, ignore_keys):
    raw_cmd = os.environ.get("BENCHSTAT") or DEFAULT_BENCHSTAT
    try:
        cmd = shlex.split(raw_cmd)
    except ValueError as error:
        raise UsageError(f"invalid BENCHSTAT value: {error}") from error
    if not cmd:
        raise UsageError("BENCHSTAT must not be empty")
    cmd.extend(["-format", "csv"])
    if ignore_keys:
        cmd.extend(["-ignore", ",".join(ignore_keys)])
    cmd.extend([f"base={base_bench}", f"head={head_bench}"])
    try:
        proc = subprocess.run(cmd, text=True, capture_output=True)
    except OSError as error:
        raise RunError(f"failed to run benchstat ({cmd[0]}): {error}") from error
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout).strip()
        raise RunError(f"benchstat failed (exit {proc.returncode}): {detail}")
    return parse_benchstat_csv(proc.stdout)


def build_compare_payload(refused, reasons, warnings, mismatches, base_fp, head_fp, rows, max_rows):
    rows_total = len(rows)
    kept_rows = rows[:max_rows]
    return {
        "schema": SCHEMA_VERSION,
        "refused": refused,
        "reasons": reasons,
        "warnings": warnings,
        "mismatches": mismatches,
        "base": base_fp,
        "head": head_fp,
        "rows": kept_rows,
        "rows_total": rows_total,
        "truncated": rows_total > max_rows,
    }


def render_compare_text(payload):
    lines = []
    if payload["refused"]:
        for reason in payload["reasons"]:
            lines.append(f"REFUSED: {reason}")
        for warning in payload["warnings"]:
            lines.append(f"WARNING: {warning}")
        return "\n".join(lines) + "\n"
    columns = (
        ("benchmark", False),
        ("unit", False),
        ("base", True),
        ("head", True),
        ("delta", True),
        ("p", False),
    )
    widths = {}
    for key, _ in columns:
        widths[key] = max(len(key), *(len(str(row[key])) for row in payload["rows"]))
    header_parts = []
    for key, right in columns:
        header_parts.append(key.rjust(widths[key]) if right else key.ljust(widths[key]))
    lines.append("  ".join(header_parts).rstrip())
    current_pkg = None
    for row in payload["rows"]:
        pkg = row.get("package")
        if pkg != current_pkg:
            current_pkg = pkg
            if pkg:
                lines.append(f"pkg: {pkg}")
        parts = []
        for key, right in columns:
            val = str(row[key])
            parts.append(val.rjust(widths[key]) if right else val.ljust(widths[key]))
        lines.append("  ".join(parts).rstrip())
    if payload["truncated"]:
        shown = len(payload["rows"])
        total = payload["rows_total"]
        lines.append(f"Showing {shown} of {total} rows (truncated; raise --max-rows to see more).")
    for warning in payload["warnings"]:
        lines.append(f"WARNING: {warning}")
    return "\n".join(lines) + "\n"


def execute_compare(base_dir, head_dir, as_json, max_rows, max_load, allow_mismatch, allow_load):
    validate_positive_int(max_rows, "--max-rows")
    if max_load is not None:
        validate_positive_float(max_load, "--max-load")
    base_fp, base_reasons = load_compare_side("base", base_dir)
    head_fp, head_reasons = load_compare_side("head", head_dir)
    reasons = base_reasons + head_reasons
    warnings = []
    mismatches = []
    if not reasons:
        reasons, warnings, mismatches = evaluate_compare_gates(
            base_fp, head_fp, max_load, allow_mismatch, allow_load
        )
    if reasons:
        payload = build_compare_payload(True, reasons, warnings, mismatches, base_fp, head_fp, [], max_rows)
        if as_json:
            print(json.dumps(payload, indent=2))
        else:
            print(render_compare_text(payload), end="")
        return 3
    ignore_keys = []
    if allow_mismatch:
        for item in mismatches:
            key = BENCHSTAT_CONFIG_KEYS.get(item["field"])
            if key and key not in ignore_keys:
                ignore_keys.append(key)
    rows = run_benchstat(base_dir / "bench.txt", head_dir / "bench.txt", ignore_keys)
    payload = build_compare_payload(False, [], warnings, mismatches, base_fp, head_fp, rows, max_rows)
    if as_json:
        print(json.dumps(payload, indent=2))
    else:
        print(render_compare_text(payload), end="")
    return 0


def run_interleaved_sides(
    base_checkout,
    head_checkout,
    out_dir,
    side_names,
    bench,
    rounds,
    benchtime,
    no_warm,
    pgo_base,
    pgo_head,
    packages,
):
    out_dir.mkdir(parents=True, exist_ok=True)
    side_a_name, side_b_name = side_names
    side_a_dir = out_dir / side_a_name
    side_b_dir = out_dir / side_b_name
    side_a_dir.mkdir()
    side_b_dir.mkdir()
    cache_state = "unwarmed" if no_warm else "warmed"
    if not no_warm:
        warm_checkout(base_checkout, packages, pgo_base)
        if (head_checkout, pgo_head) != (base_checkout, pgo_base):
            warm_checkout(head_checkout, packages, pgo_head)
    pgo_base_label = sha256_file(pgo_base) if pgo_base is not None else "auto"
    pgo_head_label = sha256_file(pgo_head) if pgo_head is not None else "auto"
    sides = (
        {"checkout": base_checkout, "dir": side_a_dir, "pgo": pgo_base, "pgo_label": pgo_base_label, "loads": []},
        {"checkout": head_checkout, "dir": side_b_dir, "pgo": pgo_head, "pgo_label": pgo_head_label, "loads": []},
    )
    for round_number in range(1, rounds + 1):
        order = (0, 1) if round_number % 2 == 1 else (1, 0)
        for index in order:
            side = sides[index]
            samples = run_timed_pass(
                side["checkout"],
                side["dir"],
                bench,
                1,
                benchtime,
                side["pgo"],
                packages,
                False,
            )
            side["loads"].extend(samples)
    for side in sides:
        write_fingerprint(
            side["checkout"],
            side["dir"],
            bench,
            rounds,
            benchtime,
            packages,
            cache_state,
            side["pgo_label"],
            side["loads"],
        )
    return side_a_dir, side_b_dir


def cmd_capture(args):
    if not args.bench:
        raise UsageError("--bench must not be empty")
    if args.benchtime is not None and not args.benchtime:
        raise UsageError("--benchtime must not be empty")
    validate_positive_int(args.count, "--count")
    if args.cpuprofile and len(args.packages) != 1:
        raise UsageError("--cpuprofile accepts exactly one package")
    checkout = validate_checkout(args.checkout)
    out_dir = validate_out_dir(args.out, (checkout,))
    pgo_path = validate_pgo_file(args.pgo)
    out_dir.mkdir(parents=True, exist_ok=True)
    cache_state = "unwarmed" if args.no_warm else "warmed"
    if not args.no_warm:
        warm_checkout(checkout, args.packages, pgo_path)
    pgo_label = sha256_file(pgo_path) if pgo_path is not None else "auto"
    load_samples = run_timed_pass(
        checkout,
        out_dir,
        args.bench,
        args.count,
        args.benchtime,
        pgo_path,
        args.packages,
        args.cpuprofile,
        exclusive=True,
    )
    write_fingerprint(
        checkout,
        out_dir,
        args.bench,
        args.count,
        args.benchtime,
        args.packages,
        cache_state,
        pgo_label,
        load_samples,
    )
    return 0


def cmd_interleave(args):
    if not args.bench:
        raise UsageError("--bench must not be empty")
    if args.benchtime is not None and not args.benchtime:
        raise UsageError("--benchtime must not be empty")
    validate_positive_int(args.rounds, "--rounds")
    base_checkout = validate_checkout(args.base)
    head_checkout = validate_checkout(args.head)
    out_dir = validate_out_dir(args.out, (base_checkout, head_checkout))
    pgo_base = validate_pgo_file(args.pgo_base)
    pgo_head = validate_pgo_file(args.pgo_head)
    run_interleaved_sides(
        base_checkout,
        head_checkout,
        out_dir,
        ("base", "head"),
        args.bench,
        args.rounds,
        args.benchtime,
        args.no_warm,
        pgo_base,
        pgo_head,
        args.packages,
    )
    return 0


def cmd_calibrate(args):
    if not args.bench:
        raise UsageError("--bench must not be empty")
    if args.benchtime is not None and not args.benchtime:
        raise UsageError("--benchtime must not be empty")
    validate_positive_int(args.rounds, "--rounds")
    validate_positive_int(args.max_rows, "--max-rows")
    if args.max_load is not None:
        validate_positive_float(args.max_load, "--max-load")
    checkout = validate_checkout(args.checkout)
    out_dir = validate_out_dir(args.out, (checkout,))
    side_a_dir, side_b_dir = run_interleaved_sides(
        checkout,
        checkout,
        out_dir,
        ("a", "b"),
        args.bench,
        args.rounds,
        args.benchtime,
        args.no_warm,
        None,
        None,
        args.packages,
    )
    return execute_compare(
        side_a_dir,
        side_b_dir,
        args.json,
        args.max_rows,
        args.max_load,
        False,
        args.allow_load,
    )


def cmd_compare(args):
    return execute_compare(
        Path(args.base),
        Path(args.head),
        args.json,
        args.max_rows,
        args.max_load,
        args.allow_mismatch,
        args.allow_load,
    )


def cmd_merge_profiles(args):
    out_path = Path(args.out)
    if out_path.exists() or out_path.is_symlink():
        raise UsageError(f"--out already exists: {args.out}")
    profiles = []
    for raw in args.profiles:
        profile = Path(raw).resolve()
        if not profile.is_file():
            raise UsageError(f"profile does not exist: {raw}")
        profiles.append(str(profile))
    try:
        proc = subprocess.run(
            ["go", "tool", "pprof", "-proto", *profiles],
            capture_output=True,
        )
    except OSError as error:
        raise RunError(f"failed to run go tool pprof: {error}") from error
    if proc.returncode != 0:
        detail = proc.stderr.decode("utf-8", errors="replace").strip()
        raise RunError(f"go tool pprof -proto failed (exit {proc.returncode}): {detail}")
    if not proc.stdout:
        raise RunError("go tool pprof -proto produced empty output")
    out_path.parent.mkdir(parents=True, exist_ok=True)
    try:
        with out_path.open("xb") as handle:
            handle.write(proc.stdout)
    except FileExistsError as error:
        raise UsageError(f"--out already exists: {args.out}") from error
    return 0


def build_parser():
    parser = BenchArgumentParser(prog="perf-bench.sh")
    subparsers = parser.add_subparsers(dest="command", required=True)

    capture = subparsers.add_parser("capture")
    capture.add_argument("--checkout", required=True)
    capture.add_argument("--out", required=True)
    capture.add_argument("--bench", required=True)
    capture.add_argument("--count", type=int, default=DEFAULT_COUNT)
    capture.add_argument("--benchtime")
    capture.add_argument("--no-warm", action="store_true")
    capture.add_argument("--cpuprofile", action="store_true")
    capture.add_argument("--pgo")
    capture.add_argument("packages", nargs="+")
    capture.set_defaults(handler=cmd_capture)

    interleave = subparsers.add_parser("interleave")
    interleave.add_argument("--base", required=True)
    interleave.add_argument("--head", required=True)
    interleave.add_argument("--out", required=True)
    interleave.add_argument("--bench", required=True)
    interleave.add_argument("--rounds", type=int, default=DEFAULT_ROUNDS)
    interleave.add_argument("--benchtime")
    interleave.add_argument("--no-warm", action="store_true")
    interleave.add_argument("--pgo-base")
    interleave.add_argument("--pgo-head")
    interleave.add_argument("packages", nargs="+")
    interleave.set_defaults(handler=cmd_interleave)

    calibrate = subparsers.add_parser("calibrate")
    calibrate.add_argument("--checkout", required=True)
    calibrate.add_argument("--out", required=True)
    calibrate.add_argument("--bench", required=True)
    calibrate.add_argument("--rounds", type=int, default=DEFAULT_ROUNDS)
    calibrate.add_argument("--benchtime")
    calibrate.add_argument("--no-warm", action="store_true")
    calibrate.add_argument("--json", action="store_true")
    calibrate.add_argument("--max-rows", type=int, default=DEFAULT_MAX_ROWS)
    calibrate.add_argument("--max-load", type=float)
    calibrate.add_argument("--allow-load", action="store_true")
    calibrate.add_argument("packages", nargs="+")
    calibrate.set_defaults(handler=cmd_calibrate)

    compare = subparsers.add_parser("compare")
    compare.add_argument("base")
    compare.add_argument("head")
    compare.add_argument("--json", action="store_true")
    compare.add_argument("--max-rows", type=int, default=DEFAULT_MAX_ROWS)
    compare.add_argument("--max-load", type=float)
    compare.add_argument("--allow-mismatch", action="store_true")
    compare.add_argument("--allow-load", action="store_true")
    compare.set_defaults(handler=cmd_compare)

    merge = subparsers.add_parser("merge-profiles")
    merge.add_argument("--out", required=True)
    merge.add_argument("profiles", nargs="+")
    merge.set_defaults(handler=cmd_merge_profiles)

    return parser


def main():
    parser = build_parser()
    args = parser.parse_args()
    return args.handler(args)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except UsageError as error:
        print(f"perf-bench: {error}", file=sys.stderr)
        sys.exit(2)
    except (RunError, OSError) as error:
        print(f"perf-bench: {error}", file=sys.stderr)
        sys.exit(1)
