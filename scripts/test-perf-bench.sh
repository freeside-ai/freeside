#!/usr/bin/env bash
# Hermetic perf-bench regressions: synthetic checkouts, stand-in go, and stub benchstat.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
tmpdir=$(mktemp -d)
cleanup() {
  rm -rf "$tmpdir"
}
trap cleanup EXIT

PYTHONDONTWRITEBYTECODE=1 python3 -I - "$root" "$tmpdir" <<'PY'
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys

root = Path(sys.argv[1]).resolve()
work = Path(sys.argv[2]).resolve()
perf_bench = root / "scripts" / "perf-bench.sh"


def write_executable(path, content):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content, encoding="utf-8")
    path.chmod(0o755)
    return path


def make_checkout(name, log_path):
    co = work / name
    (co / "daemon").mkdir(parents=True)
    (co / "scripts").mkdir(parents=True)
    helper_py = co / "scripts" / "check_standin.py"
    helper_py.write_text(
        f"""import json, os, sys
from pathlib import Path

args = sys.argv[1:]
record = {{
    "side": {name!r},
    "cwd": os.getcwd(),
    "args": args,
    "sandbox": os.environ.get("DAEMON_TEST_SANDBOX"),
}}
with open({str(log_path)!r}, "a", encoding="utf-8") as handle:
    handle.write(json.dumps(record) + "\\n")
if os.environ.get("FAKE_CHECK_FAIL") == "1":
    sys.stderr.write("synthetic check failure\\n")
    sys.exit(1)
bench_val = None
if "-bench" in args:
    bench_val = args[args.index("-bench") + 1]
if "-outputdir" in args and "-cpuprofile" in args:
    outdir = Path(args[args.index("-outputdir") + 1])
    prof = args[args.index("-cpuprofile") + 1]
    (outdir / prof).write_bytes(b"fake-cpu-profile")
if "-o" in args:
    Path(args[args.index("-o") + 1]).write_bytes(b"fake-test-binary")
if bench_val == "^$":
    print("PASS")
    print("PASS: daemon test -- warm")
    sys.exit(0)
count = int(args[args.index("-count") + 1]) if "-count" in args else 1
print("goos: darwin")
print("goarch: arm64")
print("pkg: github.com/freeside-ai/freeside/daemon/internal/signet")
print("cpu: Apple M1 Pro")
for _ in range(count):
    print("BenchmarkBootstrapAtScale/200-8\\t1000\\t1000000 ns/op\\t1024 B/op\\t10 allocs/op")
print("PASS")
print("ok  \\tgithub.com/freeside-ai/freeside/daemon/internal/signet\\t0.100s")
print("PASS: daemon test -- bench")
""",
        encoding="utf-8",
    )
    check_script = f'#!/usr/bin/env bash\nexec "{sys.executable}" -I "$(dirname "$0")/check_standin.py" "$@"\n'
    write_executable(co / "scripts" / "check.sh", check_script)
    git_env = {
        "PATH": os.environ["PATH"],
        "GIT_CONFIG_GLOBAL": "/dev/null",
        "GIT_CONFIG_NOSYSTEM": "1",
    }
    git_base = [
        "git",
        "-C",
        str(co),
        "-c",
        "init.defaultBranch=main",
        "-c",
        "user.name=Test",
        "-c",
        "user.email=test@example.invalid",
        "-c",
        "commit.gpgsign=false",
    ]
    subprocess.run([*git_base, "init", "-q"], env=git_env, check=True)
    subprocess.run([*git_base, "add", "."], env=git_env, check=True)
    subprocess.run([*git_base, "commit", "-q", "-m", f"init {name}"], env=git_env, check=True)
    sha = subprocess.check_output([*git_base, "rev-parse", "HEAD"], env=git_env, text=True).strip()
    return co, sha


bin_dir = work / "bin"
bin_dir.mkdir()
fake_go = write_executable(
    bin_dir / "go",
    f"""#!{sys.executable}
import sys
from pathlib import Path

args = sys.argv[1:]
while len(args) >= 2 and args[0] == "-C":
    args = args[2:]
if args == ["env", "GOVERSION"]:
    print("go1.27.5")
    sys.exit(0)
if len(args) >= 4 and args[:3] == ["tool", "pprof", "-proto"]:
    parts = [Path(p).read_bytes() for p in args[3:]]
    sys.stdout.buffer.write(b"MERGED:" + b"+".join(parts))
    sys.exit(0)
sys.stderr.write(f"unexpected fake go args: {{args!r}}\\n")
sys.exit(9)
""",
)

benchstat_log = work / "benchstat.log"
stub_csv = "\n".join(
    [
        "goos: darwin",
        "goarch: arm64",
        "pkg: github.com/freeside-ai/freeside/daemon/internal/signet",
        "cpu: Apple M1 Pro",
        ",base,,head,,,",
        ",sec/op,CI,sec/op,CI,vs base,P",
        "BootstrapAtScale/200-8,0.01025,2%,0.009125,2%,-10.98%,p=0.002 n=10",
        "BootstrapAtScale/800-8,0.0412,3%,0.0398,2%,~,p=0.481 n=10",
        "GetRunAtScale/200-8,0.00112,1%,0.00095,1%,-15.18%,p=0.000 n=10",
        "geomean,0.00779,,0.00699,,-10.27%,",
        "",
        ",base,,head,,,",
        ",B/op,CI,B/op,CI,vs base,P",
        "BootstrapAtScale/200-8,1024,0%,512,0%,-50.00%,p=0.002 n=10",
        "BootstrapAtScale/800-8,4096,0%,4096,0%,~,p=1.000 n=10",
        "geomean,2048,,1448.15,,-29.29%,",
        "",
    ]
)
stub_benchstat = write_executable(
    bin_dir / "stub-benchstat",
    f"""#!{sys.executable}
import json, os, sys
with open({str(benchstat_log)!r}, "a", encoding="utf-8") as handle:
    handle.write(json.dumps(sys.argv[1:]) + "\\n")
if os.environ.get("STUB_BENCHSTAT_BAD_CSV") == "1":
    print("not,a,known,layout")
    sys.exit(0)
sys.stdout.write({stub_csv!r})
""",
)

base_env = os.environ.copy()
base_env["PATH"] = f"{bin_dir}:{base_env['PATH']}"
base_env["BENCHSTAT"] = str(stub_benchstat)


def run_cli(args, extra_env=None):
    env = base_env.copy()
    if extra_env:
        env.update(extra_env)
    return subprocess.run(
        ["bash", str(perf_bench), *args],
        env=env,
        text=True,
        capture_output=True,
    )


def read_jsonl(path):
    if not path.exists():
        return []
    return [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines() if line]


check_log = work / "check.jsonl"
base_co, base_sha = make_checkout("base", check_log)
head_co, head_sha = make_checkout("head", check_log)

pgo_file = work / "sample.pgo"
pgo_bytes = b"synthetic-pgo-payload"
pgo_file.write_bytes(pgo_bytes)
pgo_digest = f"sha256:{hashlib.sha256(pgo_bytes).hexdigest()}"

out_cap = work / "cap-1"
res = run_cli(
    [
        "capture",
        "--checkout",
        str(base_co),
        "--out",
        str(out_cap),
        "--bench",
        "AtScale",
        "--count",
        "7",
        "--benchtime",
        "200ms",
        "--pgo",
        str(pgo_file),
        "./internal/signet",
    ]
)
assert res.returncode == 0, res.stderr
fp = json.loads((out_cap / "fingerprint.json").read_text(encoding="utf-8"))
assert fp["git_sha"] == base_sha
assert fp["dirty"] is False
assert fp["os"] == "darwin"
assert fp["arch"] == "arm64"
assert fp["cpu"] == "Apple M1 Pro"
assert fp["go_version"] == "go1.27.5"
assert fp["gomaxprocs"] == 8
assert fp["ncpu"] == os.cpu_count()
assert set(fp["load_1m"].keys()) == {"start", "end", "max"}
assert fp["load_1m"]["max"] >= fp["load_1m"]["start"]
assert fp["load_1m"]["max"] >= fp["load_1m"]["end"]
assert fp["cache_state"] == "warmed"
assert fp["count"] == 7
assert fp["benchtime"] == "200ms"
assert fp["bench"] == "AtScale"
assert fp["packages"] == ["./internal/signet"]
assert fp["pgo"] == pgo_digest

calls = read_jsonl(check_log)
assert len(calls) == 2
assert calls[0]["args"][:9] == ["daemon", "test", "--", "-run", "^$", "-bench", "^$", "-p", "1"]
assert f"-pgo={pgo_file.resolve()}" in calls[0]["args"]
timed_args = calls[1]["args"]
assert timed_args[:3] == ["daemon", "test", "--"]
assert "-run" in timed_args and timed_args[timed_args.index("-run") + 1] == "^$"
assert "-bench" in timed_args and timed_args[timed_args.index("-bench") + 1] == "AtScale"
assert "-benchmem" in timed_args
assert "-p" in timed_args and timed_args[timed_args.index("-p") + 1] == "1"
assert "-count" in timed_args and timed_args[timed_args.index("-count") + 1] == "7"
assert "-benchtime" in timed_args and timed_args[timed_args.index("-benchtime") + 1] == "200ms"
assert f"-pgo={pgo_file.resolve()}" in timed_args

out_fail = work / "cap-fail"
res = run_cli(
    [
        "capture",
        "--checkout",
        str(base_co),
        "--out",
        str(out_fail),
        "--bench",
        "AtScale",
        "--no-warm",
        "./internal/signet",
    ],
    extra_env={"FAKE_CHECK_FAIL": "1"},
)
assert res.returncode == 1
assert not (out_fail / "fingerprint.json").exists()
res = run_cli(["compare", str(out_fail), str(out_cap)])
assert res.returncode == 3
assert not benchstat_log.exists()

check_log.unlink()
out_interleave = work / "interleave-1"
res = run_cli(
    [
        "interleave",
        "--base",
        str(base_co),
        "--head",
        str(head_co),
        "--out",
        str(out_interleave),
        "--bench",
        "AtScale",
        "--rounds",
        "2",
        "./internal/signet",
    ]
)
assert res.returncode == 0, res.stderr
interleave_calls = read_jsonl(check_log)
timed_sides = [
    call["side"]
    for call in interleave_calls
    if "-bench" in call["args"] and call["args"][call["args"].index("-bench") + 1] != "^$"
]
assert timed_sides == ["base", "head", "head", "base"], timed_sides
assert json.loads((out_interleave / "base" / "fingerprint.json").read_text(encoding="utf-8"))["git_sha"] == base_sha
assert json.loads((out_interleave / "head" / "fingerprint.json").read_text(encoding="utf-8"))["git_sha"] == head_sha
assert json.loads((out_interleave / "base" / "fingerprint.json").read_text(encoding="utf-8"))["count"] == 2

out_cal = work / "cal-1"
res = run_cli(
    [
        "calibrate",
        "--checkout",
        str(base_co),
        "--out",
        str(out_cal),
        "--bench",
        "AtScale",
        "--rounds",
        "2",
        "--allow-load",
        "./internal/signet",
    ]
)
assert res.returncode == 0, res.stderr
assert (out_cal / "a" / "fingerprint.json").is_file()
assert (out_cal / "b" / "fingerprint.json").is_file()
assert "BootstrapAtScale/200-8" in res.stdout
assert "sample count below 6" in res.stdout

res = run_cli(
    [
        "capture",
        "--checkout",
        str(base_co),
        "--out",
        str(work / "prof-bad"),
        "--bench",
        "AtScale",
        "--cpuprofile",
        "./internal/signet",
        "./internal/importer",
    ]
)
assert res.returncode == 2

check_log.unlink()
out_prof = work / "prof-ok"
res = run_cli(
    [
        "capture",
        "--checkout",
        str(base_co),
        "--out",
        str(out_prof),
        "--bench",
        "AtScale",
        "--no-warm",
        "--cpuprofile",
        "--count",
        "1",
        "./internal/importer",
    ]
)
assert res.returncode == 0, res.stderr
prof_calls = read_jsonl(check_log)
assert len(prof_calls) == 1
assert prof_calls[0]["sandbox"] == "0"
prof_args = prof_calls[0]["args"]
assert "-cpuprofile" in prof_args and prof_args[prof_args.index("-cpuprofile") + 1] == "cpu.pprof"
assert "-outputdir" in prof_args and prof_args[prof_args.index("-outputdir") + 1] == str(out_prof.resolve())
assert "-o" in prof_args and prof_args[prof_args.index("-o") + 1] == str((out_prof / "importer.test").resolve())
assert (out_prof / "cpu.pprof").is_file()
assert (out_prof / "importer.test").is_file()
assert json.loads((out_prof / "fingerprint.json").read_text(encoding="utf-8"))["cache_state"] == "unwarmed"

non_empty = work / "non-empty"
non_empty.mkdir()
(non_empty / "existing").write_text("keep", encoding="utf-8")
res = run_cli(
    [
        "capture",
        "--checkout",
        str(base_co),
        "--out",
        str(non_empty),
        "--bench",
        "AtScale",
        "./internal/signet",
    ]
)
assert res.returncode == 2
assert (non_empty / "existing").read_text(encoding="utf-8") == "keep"

res = run_cli(
    [
        "capture",
        "--checkout",
        str(base_co),
        "--out",
        str(base_co / "inside-out"),
        "--bench",
        "AtScale",
        "./internal/signet",
    ]
)
assert res.returncode == 2
assert not (base_co / "inside-out").exists()


def write_sidecar(directory, overrides=None):
    directory.mkdir(parents=True, exist_ok=True)
    (directory / "bench.txt").write_text("BenchmarkStub-8 1 100 ns/op\n", encoding="utf-8")
    data = {
        "git_sha": "abc123",
        "dirty": False,
        "os": "darwin",
        "arch": "arm64",
        "cpu": "Apple M1 Pro",
        "go_version": "go1.27.5",
        "gomaxprocs": 8,
        "ncpu": 10,
        "load_1m": {"start": 1.2, "end": 1.5, "max": 2.0},
        "cache_state": "warmed",
        "count": 10,
        "benchtime": "200ms",
        "bench": "AtScale",
        "packages": ["./internal/signet"],
        "pgo": "auto",
    }
    if overrides:
        data.update(overrides)
    (directory / "fingerprint.json").write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")


if benchstat_log.exists():
    benchstat_log.unlink()

side_base = work / "cmp-base"
side_cpu = work / "cmp-cpu"
write_sidecar(side_base)
write_sidecar(side_cpu, {"cpu": "Apple M2 Max"})

res = run_cli(["compare", str(side_base), str(side_cpu), "--json"])
assert res.returncode == 3
assert not benchstat_log.exists()
refused_doc = json.loads(res.stdout)
assert refused_doc["schema"] == "perf-bench/v1"
assert refused_doc["refused"] is True
assert any("cpu" in r for r in refused_doc["reasons"])
assert refused_doc["mismatches"] == [{"field": "cpu", "base": "Apple M1 Pro", "head": "Apple M2 Max"}]
assert refused_doc["rows"] == []

res = run_cli(["compare", str(side_base), str(side_cpu), "--allow-mismatch", "--json"])
assert res.returncode == 0, res.stderr
assert len(read_jsonl(benchstat_log)) == 1
assert "-ignore" in read_jsonl(benchstat_log)[0]
assert "cpu" in read_jsonl(benchstat_log)[0]
allowed_doc = json.loads(res.stdout)
assert allowed_doc["refused"] is False
assert any("--allow-mismatch" in w for w in allowed_doc["warnings"])

benchstat_log.unlink()
side_procs = work / "cmp-procs"
write_sidecar(side_procs, {"gomaxprocs": 10})
res = run_cli(["compare", str(side_base), str(side_procs), "--allow-mismatch", "--json"])
assert res.returncode == 0, res.stderr
procs_calls = read_jsonl(benchstat_log)
assert len(procs_calls) == 1
assert "-ignore" in procs_calls[0]
assert procs_calls[0][procs_calls[0].index("-ignore") + 1] == "/gomaxprocs"

benchstat_log.unlink()
side_hot = work / "cmp-hot"
write_sidecar(side_hot, {"load_1m": {"start": 2.0, "end": 12.5, "max": 12.5}})

res = run_cli(["compare", str(side_base), str(side_hot), "--max-load", "8"])
assert res.returncode == 3
assert not benchstat_log.exists()
assert "REFUSED:" in res.stdout
assert "12.50" in res.stdout

res = run_cli(["compare", str(side_base), str(side_hot), "--max-load", "8", "--allow-load", "--json"])
assert res.returncode == 0, res.stderr
hot_doc = json.loads(res.stdout)
assert hot_doc["refused"] is False
assert any("--allow-load" in w for w in hot_doc["warnings"])

side_head_ok = work / "cmp-head-ok"
write_sidecar(side_head_ok, {"git_sha": "def456", "dirty": True, "pgo": pgo_digest})
res = run_cli(["compare", str(side_base), str(side_head_ok), "--json", "--max-rows", "2"])
assert res.returncode == 0, res.stderr
bounded = json.loads(res.stdout)
assert bounded["schema"] == "perf-bench/v1"
assert bounded["refused"] is False
assert len(bounded["rows"]) == 2
assert bounded["rows_total"] == 5
assert bounded["truncated"] is True
assert bounded["rows"][0]["package"] == "github.com/freeside-ai/freeside/daemon/internal/signet"
assert bounded["rows"][0]["benchmark"] == "BootstrapAtScale/200-8"
assert bounded["rows"][0]["unit"] == "sec/op"

res = run_cli(["compare", str(side_base), str(side_head_ok), "--max-rows", "2"])
assert res.returncode == 0, res.stderr
assert "pkg: github.com/freeside-ai/freeside/daemon/internal/signet" in res.stdout
assert "Showing 2 of 5 rows" in res.stdout

res = run_cli(
    ["compare", str(side_base), str(side_head_ok)],
    extra_env={"STUB_BENCHSTAT_BAD_CSV": "1"},
)
assert res.returncode == 1

prof_a = work / "a.pprof"
prof_b = work / "b.pprof"
prof_a.write_bytes(b"AAA")
prof_b.write_bytes(b"BBB")
merged = work / "merged.pgo"
res = run_cli(["merge-profiles", "--out", str(merged), str(prof_a), str(prof_b)])
assert res.returncode == 0, res.stderr
assert merged.read_bytes() == b"MERGED:AAA+BBB"

res = run_cli(["merge-profiles", "--out", str(merged), str(prof_a)])
assert res.returncode == 2
assert merged.read_bytes() == b"MERGED:AAA+BBB"

print("perf-bench: all hermetic regressions passed")
PY
