#!/usr/bin/env bash
# test-prune-actions-caches.sh: hermetic tests for scripts/prune-actions-caches.py
# and guards on workflow permissions, the prune workflow, and cache keys across
# .github/workflows/. Needs python3 and ruby, whose standard library parses the
# workflow YAML; no network and no real gh calls.
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
python3 -I - "$ROOT" <<'PY'
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

root = Path(sys.argv[1])
sys.dont_write_bytecode = True
script_path = root / "scripts/prune-actions-caches.py"
spec = importlib.util.spec_from_file_location("prune_actions_caches", script_path)
mod = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = mod
spec.loader.exec_module(mod)

HEX64 = "a" * 64
HEX40 = "b" * 40
HEX64_2 = "c" * 64
HEX40_2 = "d" * 40

FAKE_GH = """#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys

state_dir = Path(os.environ["FAKE_GH_STATE"])
log_path = state_dir / "calls.jsonl"
with log_path.open("a", encoding="utf-8") as fh:
    fh.write(json.dumps(sys.argv[1:]) + "\\n")

config = json.loads((state_dir / "config.json").read_text(encoding="utf-8"))
args = sys.argv[1:]
if len(args) >= 3 and args[0] == "api" and "-X" in args and "DELETE" in args:
    endpoint = args[-1]
    cache_id = endpoint.rsplit("/", 1)[-1]
    responses = config.get("delete_responses", {})
    resp = responses.get(cache_id, responses.get("*", {"rc": 0, "stdout": "", "stderr": ""}))
    if resp.get("stdout"):
        sys.stdout.write(resp["stdout"])
    if resp.get("stderr"):
        sys.stderr.write(resp["stderr"])
    raise SystemExit(resp.get("rc", 0))

endpoint = args[-1] if args else ""
if "/pulls?" in endpoint or endpoint.endswith("/pulls"):
    pulls_resp = config.get("pulls_response", {"rc": 0, "stdout": "[[]]", "stderr": ""})
    if pulls_resp.get("stdout"):
        sys.stdout.write(pulls_resp["stdout"])
    if pulls_resp.get("stderr"):
        sys.stderr.write(pulls_resp["stderr"])
    raise SystemExit(pulls_resp.get("rc", 0))

list_resp = config.get("list_response", {"rc": 0, "stdout": "[]", "stderr": ""})
if list_resp.get("stdout"):
    sys.stdout.write(list_resp["stdout"])
if list_resp.get("stderr"):
    sys.stderr.write(list_resp["stderr"])
raise SystemExit(list_resp.get("rc", 0))
"""


READ_WORKFLOWS = ("puts JSON.generate(ARGV.to_h { |p| "
                  "[File.basename(p), YAML.safe_load(File.read(p), aliases: true)] })")
WORKFLOWS = json.loads(subprocess.run(
    ["ruby", "-ryaml", "-rjson", "-e", READ_WORKFLOWS,
     *map(str, sorted((root / ".github/workflows").glob("*.y*ml")))],
    check=True, stdout=subprocess.PIPE, text=True).stdout)
PRUNE_WORKFLOW = WORKFLOWS["actions-cache-prune.yml"]
EXTRA_GRANTS = {
    ("actions-cache-prune.yml", "prune", "actions", "write"),
    ("actions-cache-prune.yml", "prune", "pull-requests", "read"),
    ("daemon-ci.yml", "macos-main-wait", "actions", "read"),
    ("daemon-vuln.yml", "scan", "issues", "write"),
    ("pull-request.yml", "daemon", "actions", "read"),
    ("pull-request.yml", "select", "pull-requests", "read"),
}


def steps_using(action: str):
    for file, workflow in WORKFLOWS.items():
        for name, job in workflow["jobs"].items():
            for step in job.get("steps", []):
                if re.match(re.escape(action) + "[@/]", step.get("uses", "")):
                    yield file, name, step


def render_cache_key_template(template: str, image: str = "macos27") -> str:
    def replace_expr(match: re.Match[str]) -> str:
        expr = match.group(1).strip()
        if expr == "runner.os":
            return "Linux"
        if expr == "runner.arch":
            return "X64"
        if expr == "github.job":
            return "build-and-test"
        if expr == "github.sha":
            return HEX40
        if expr.startswith("hashFiles(") and expr.endswith(")"):
            return HEX64
        if re.fullmatch(r"steps\.[A-Za-z0-9_-]+\.outputs\.tree", expr):
            return HEX40
        if re.fullmatch(r"steps\.[A-Za-z0-9_-]+\.outputs\.go-version", expr):
            return "1.27.4"
        if re.fullmatch(r"steps\.[A-Za-z0-9_-]+\.outputs\.image", expr):
            return image
        if re.fullmatch(r"steps\.[A-Za-z0-9_-]+\.outputs\.platform", expr):
            return "ubuntu24.04"
        if re.fullmatch(r"steps\.[A-Za-z0-9_-]+\.outputs\.xcode", expr):
            return "27B52"
        if re.fullmatch(r"steps\.[A-Za-z0-9_-]+\.outputs\.toolchain", expr):
            return "swiftlang-6.4.2.1.9"
        if expr == "env.GOLANGCI_LINT_VERSION":
            return "v2.15.0"
        if expr == "env.GOFLAGS":
            return "-trimpath"
        if expr == "matrix.kind == 'integration' && 'integration' || 'rest'":
            return "integration"
        raise ValueError(f"unsupported cache key expression: {expr!r}")

    rendered = re.sub(r"\$\{\{\s*(.*?)\s*\}\}", replace_expr, template)
    if "${{" in rendered or "}}" in rendered:
        raise ValueError(f"unclosed cache key expression in {template!r}")
    return rendered


def make_cache(
    cache_id: int,
    key: str,
    created_at: str,
    size_in_bytes: int = 1000,
    ref: str = "refs/heads/main",
) -> dict:
    return {
        "id": cache_id,
        "key": key,
        "ref": ref,
        "size_in_bytes": size_in_bytes,
        "created_at": created_at,
    }


class TestClassificationAndPlanning(unittest.TestCase):
    def test_all_seven_groups_and_version_grouping(self):
        cases = [
            (
                f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40}",
                ("daemon-build-v2:Linux:X64:static", "sha"),
            ),
            (
                f"daemon-build-v2-Linux-X64-1.28.0-rc1-rest-{HEX64_2}-{HEX40_2}",
                ("daemon-build-v2:Linux:X64:rest", "sha"),
            ),
            (
                f"daemon-build-v2-macOS-ARM64-1.27.4-integration-{HEX64}-{HEX40}",
                ("daemon-build-v2:macOS:ARM64:integration", "sha"),
            ),
            (
                f"daemon-lint-v1-Linux-X64-1.27.4-v2.15.0--trimpath-{HEX64}-{HEX40}",
                ("daemon-lint-v1:Linux:X64", "sha"),
            ),
            (
                f"daemon-lint-v1-Linux-X64-1.27.4-v2.15.0-{HEX64}-{HEX40}",
                ("daemon-lint-v1:Linux:X64", "sha"),
            ),
            (
                f"swift-build-v3-macOS-ARM64-macos27-27B52-swiftlang-6.4.2.1.9-{HEX40}",
                ("swift-build-v3:macOS:ARM64:hosted", "sha"),
            ),
            (
                f"swift-build-v3-macOS-ARM64-macos28-28A1-swiftlang-6.5.0-{HEX40_2}",
                ("swift-build-v3:macOS:ARM64:hosted", "sha"),
            ),
            (
                f"swift-linux-build-v1-Linux-X64-ubuntu24.04-swift-6.3-RELEASE-{HEX40}",
                ("swift-linux-build-v1:Linux:X64", "sha"),
            ),
            (
                f"swift-linux-build-v1-Linux-X64-ubuntu26.04-swift-6.4-RELEASE-{HEX40_2}",
                ("swift-linux-build-v1:Linux:X64", "sha"),
            ),
            (
                f"swift-comment-tools-build-v1-Linux-X64-ubuntu24.04-swift-6.3-RELEASE-{HEX40}",
                ("swift-comment-tools-build-v1:Linux:X64", "sha"),
            ),
            (
                f"swift-comment-tools-build-v1-Linux-X64-ubuntu26.04-swift-6.4-RELEASE-{HEX40_2}",
                ("swift-comment-tools-build-v1:Linux:X64", "sha"),
            ),
            (
                f"convergence-harness-v2-macOS-ARM64-{HEX40}",
                ("convergence-harness-v2:macOS:ARM64", "sha"),
            ),
            (
                f"go-mod-Linux-{HEX64}",
                ("go-mod:Linux", "deps"),
            ),
            (
                f"go-mod-macOS-{HEX64}",
                ("go-mod:macOS", "deps"),
            ),
            (
                f"swiftpm-mirror-v1-{HEX64}",
                ("swiftpm-mirror-v1", "deps"),
            ),
            (
                f"app-generate-v1-Linux-X64-ubuntu24-swift-6.3-RELEASE-0123456789ab-{HEX64}",
                ("app-generate-v1:Linux:X64", "deps"),
            ),
            (
                f"app-generate-v1-Linux-X64-ubuntu26-swift-6.4-RELEASE-ba9876543210-{HEX64_2}",
                ("app-generate-v1:Linux:X64", "deps"),
            ),
            (
                f"swiftpm-Linux-linux-{HEX64}",
                ("swiftpm:Linux:linux", "deps"),
            ),
            (
                f"swiftpm-macOS-build-and-test-{HEX64}",
                ("swiftpm:macOS:build-and-test", "deps"),
            ),
            (
                f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64}",
                ("setup-go:Linux:x64", "deps"),
            ),
            (
                f"setup-go-macOS-arm64-macOS-15-go-1.27.4-{HEX64_2}",
                ("setup-go:macOS:arm64", "deps"),
            ),
        ]
        for key, expected in cases:
            with self.subTest(key=key):
                self.assertEqual(mod.classify_key(key), expected)

    def test_rejects_trailing_newline_and_partial_matches(self):
        bad_keys = [
            f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40}\n",
            f"daemon-lint-v1-Linux-X64-1.27.4-v2.15.0--trimpath-{HEX64}-{HEX40}\n",
            f"swift-build-v3-macOS-ARM64-macos27-{HEX40}\n",
            f"swift-linux-build-v1-Linux-X64-ubuntu24.04-swift-6.3-RELEASE-{HEX40}\n",
            f"swift-comment-tools-build-v1-Linux-X64-ubuntu24.04-swift-6.3-RELEASE-{HEX40}\n",
            f"convergence-harness-v2-macOS-ARM64-{HEX40}\n",
            f"go-mod-Linux-{HEX64}\n",
            f"swiftpm-mirror-v1-{HEX64}\n",
            f"app-generate-v1-Linux-X64-ubuntu24-swift-6.3-RELEASE-0123456789ab-{HEX64}\n",
            f"swiftpm-Linux-linux-{HEX64}\n",
            f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64}\n",
            f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64[:63]}",
            f"setup-go-Linux-x64-{HEX64}",
            f"prefix-go-mod-Linux-{HEX64}",
            f"go-mod-Linux-{HEX64}-extra",
            f"daemon-build-v2-Linux-X64-1.27.4-unknown-{HEX64}-{HEX40}",
            f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64.upper()}-{HEX40}",
            f"convergence-harness-v2-macOS-ARM64-{HEX40[:39]}",
            f"swiftpm-mirror-v2-{HEX64}",
            "unrecognized-cache-key",
        ]
        for key in bad_keys:
            with self.subTest(key=key):
                self.assertIsNone(mod.classify_key(key))

    def test_retention_ordering_tie_break_ref_filter_and_unmatched(self):
        raw = [
            {
                "actions_caches": [
                    make_cache(10, f"daemon-build-v2-Linux-X64-1.27.4-rest-{HEX64}-{HEX40}", "2026-12-10T01:00:00Z", 100),
                    make_cache(12, f"daemon-build-v2-Linux-X64-1.27.4-rest-{HEX64}-{HEX40_2}", "2026-12-10T02:00:00Z", 200),
                    make_cache(11, f"daemon-build-v2-Linux-X64-1.28.0-rest-{HEX64}-{HEX40}", "2026-12-10T02:00:00Z", 300),
                    make_cache(13, f"daemon-build-v2-Linux-X64-1.27.4-rest-{HEX64}-{HEX40}", "2026-12-10T03:00:00Z", 400, ref="refs/pull/4451/merge"),
                    make_cache(20, f"go-mod-Linux-{HEX64}", "2026-12-01T00:00:00Z", 500),
                    make_cache(21, f"go-mod-Linux-{HEX64_2}", "2026-12-02T00:00:00Z", 600),
                    make_cache(22, f"go-mod-Linux-{HEX64}", "2026-12-03T00:00:00Z", 700),
                    make_cache(30, "custom-other-cache-key", "2026-12-01T00:00:00Z", 800),
                    make_cache(40, f"daemon-lint-v1-Linux-X64-1.27.4-v2.15.0-{HEX64}-{HEX40}", "2026-12-08T00:00:00Z", 900),
                    make_cache(41, f"daemon-lint-v1-Linux-X64-1.27.4-v2.15.0--trimpath-{HEX64}-{HEX40}", "2026-12-09T00:00:00Z", 1000),
                    make_cache(42, f"daemon-lint-v1-Linux-X64-1.27.4-v2.15.0--trimpath-{HEX64}-{HEX40_2}", "2026-12-10T00:00:00Z", 1100),
                ]
            }
        ]
        entries = mod.decode_and_validate_pages(json.dumps(raw))
        plan = mod.build_plan(entries, "refs/heads/main", keep=2, keep_deps=1)

        self.assertEqual(plan.ignored_other_ref, 1)
        by_group = {g.group: g for g in plan.groups}
        self.assertEqual([e.cache_id for e in by_group["daemon-build-v2:Linux:X64:rest"].kept], [12, 11])
        self.assertEqual([e.cache_id for e in by_group["daemon-build-v2:Linux:X64:rest"].to_delete], [10])
        self.assertEqual([e.cache_id for e in by_group["go-mod:Linux"].kept], [22])
        self.assertEqual([e.cache_id for e in by_group["go-mod:Linux"].to_delete], [21, 20])
        self.assertEqual([e.cache_id for e in by_group["daemon-lint-v1:Linux:X64"].kept], [42, 41])
        self.assertEqual([e.cache_id for e in by_group["daemon-lint-v1:Linux:X64"].to_delete], [40])
        self.assertEqual([e.cache_id for e in plan.unmatched], [30])
        self.assertEqual([e.cache_id for _, e in plan.to_delete], [10, 40, 21, 20])

    def test_tie_break_keeps_higher_id_when_same_created_at(self):
        raw = [
            {
                "actions_caches": [
                    make_cache(100, f"convergence-harness-v2-macOS-ARM64-{HEX40}", "2026-12-10T02:00:00Z"),
                    make_cache(102, f"convergence-harness-v2-macOS-ARM64-{HEX40_2}", "2026-12-10T02:00:00Z"),
                    make_cache(101, f"convergence-harness-v2-macOS-ARM64-{HEX40}", "2026-12-10T02:00:00Z"),
                ]
            }
        ]
        entries = mod.decode_and_validate_pages(json.dumps(raw))
        plan = mod.build_plan(entries, "refs/heads/main", keep=2, keep_deps=2)
        group = plan.groups[0]
        self.assertEqual([e.cache_id for e in group.kept], [102, 101])
        self.assertEqual([e.cache_id for e in group.to_delete], [100])

    def test_multipage_dedup_and_conflict_detection(self):
        entry = make_cache(55, f"go-mod-Linux-{HEX64}", "2026-12-10T02:00:00.5Z", 123)
        dup_same = make_cache(55, f"go-mod-Linux-{HEX64}", "2026-12-10T02:00:00.500000+00:00", 123)
        other = make_cache(56, f"go-mod-Linux-{HEX64_2}", "2026-12-10T03:00:00Z", 456)
        entries = mod.decode_and_validate_pages(
            json.dumps([{"actions_caches": [entry]}, {"actions_caches": [dup_same, other]}])
        )
        self.assertEqual(sorted(e.cache_id for e in entries), [55, 56])

        for field, value in [
            ("key", f"go-mod-macOS-{HEX64}"),
            ("ref", "refs/heads/other"),
            ("created_at", "2026-12-10T02:00:01Z"),
        ]:
            with self.subTest(conflict_field=field):
                bad = dict(entry, **{field: value})
                with self.assertRaises(mod.SchemaError):
                    mod.decode_and_validate_pages(
                        json.dumps([{"actions_caches": [entry]}, {"actions_caches": [bad]}])
                    )

    def test_schema_validation_rejects_malformed_payloads(self):
        good = make_cache(1, f"go-mod-Linux-{HEX64}", "2026-12-10T00:00:00Z", 10)
        bad_payloads = [
            "not json",
            json.dumps({"actions_caches": [good]}),
            json.dumps(["not-a-page-object"]),
            json.dumps([{}]),
            json.dumps([{"actions_caches": None}]),
            json.dumps([{"actions_caches": ["not-an-entry"]}]),
            json.dumps([{"actions_caches": [dict(good, id=0)]}]),
            json.dumps([{"actions_caches": [dict(good, id=-5)]}]),
            json.dumps([{"actions_caches": [dict(good, id=True)]}]),
            json.dumps([{"actions_caches": [dict(good, id="1")]}]),
            json.dumps([{"actions_caches": [dict(good, id=1.5)]}]),
            json.dumps([{"actions_caches": [dict(good, key="")]}]),
            json.dumps([{"actions_caches": [dict(good, key=123)]}]),
            json.dumps([{"actions_caches": [dict(good, ref=None)]}]),
            json.dumps([{"actions_caches": [dict(good, size_in_bytes=-1)]}]),
            json.dumps([{"actions_caches": [dict(good, size_in_bytes=True)]}]),
            json.dumps([{"actions_caches": [dict(good, size_in_bytes="10")]}]),
            json.dumps([{"actions_caches": [dict(good, created_at="")]}]),
            json.dumps([{"actions_caches": [dict(good, created_at="2026-12-10T00:00:00")]}]),
            json.dumps([{"actions_caches": [dict(good, created_at="2026-02-30T00:00:00Z")]}]),
            json.dumps([{"actions_caches": [dict(good, created_at="2026-12-10T00:00:00Z\n")]}]),
        ]
        for payload in bad_payloads:
            with self.subTest(payload=payload[:80]):
                with self.assertRaises(mod.SchemaError):
                    mod.decode_and_validate_pages(payload)

    def test_decode_and_validate_open_prs(self):
        self.assertEqual(mod.decode_and_validate_open_prs("[[]]"), frozenset())
        multi = [
            [{"number": 10, "state": "open"}, {"number": 20, "state": "open"}],
            [{"number": 20, "state": "open"}, {"number": 30, "state": "open"}],
        ]
        self.assertEqual(mod.decode_and_validate_open_prs(json.dumps(multi)), frozenset({10, 20, 30}))

        bad_payloads = [
            "not json",
            "{}",
            "[]",
            json.dumps([{"number": 1, "state": "open"}]),
            json.dumps([None]),
            json.dumps([["not-a-dict"]]),
            json.dumps([[{"number": 0, "state": "open"}]]),
            json.dumps([[{"number": -1, "state": "open"}]]),
            json.dumps([[{"number": True, "state": "open"}]]),
            json.dumps([[{"number": "42", "state": "open"}]]),
            json.dumps([[{"number": 42, "state": "closed"}]]),
            json.dumps([[{"number": 42}]]),
            json.dumps([[{"state": "open"}]]),
        ]
        for payload in bad_payloads:
            with self.subTest(payload=payload[:80]):
                with self.assertRaises(mod.SchemaError):
                    mod.decode_and_validate_open_prs(payload)

    def test_closed_pr_and_setup_go_planning(self):
        raw = [
            {
                "actions_caches": [
                    make_cache(1, f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64}", "2026-12-01T00:00:00Z", 100),
                    make_cache(2, f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64_2}", "2026-12-02T00:00:00Z", 200),
                    make_cache(3, f"daemon-build-v2-Linux-X64-1.27.4-rest-{HEX64}-{HEX40}", "2026-12-03T00:00:00Z", 300, ref="refs/pull/4477/merge"),
                    make_cache(4, f"go-mod-macOS-{HEX64}", "2026-12-04T00:00:00Z", 400, ref="refs/pull/4489/merge"),
                    make_cache(5, f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64}", "2026-12-05T00:00:00Z", 500, ref="refs/pull/4490/merge"),
                    make_cache(6, "measurement-custom-key", "2026-12-05T00:00:00Z", 600, ref="refs/pull/4477/merge"),
                    make_cache(7, f"daemon-build-v2-Linux-X64-1.27.4-rest-{HEX64}-{HEX40}", "2026-12-06T00:00:00Z", 700, ref="refs/pull/4501/merge"),
                    make_cache(8, f"go-mod-Linux-{HEX64}", "2026-12-06T00:00:00Z", 800, ref="refs/heads/feature"),
                    make_cache(9, f"go-mod-Linux-{HEX64}", "2026-12-06T00:00:00Z", 900, ref="refs/pull/4477/head"),
                    make_cache(10, f"go-mod-Linux-{HEX64}", "2026-12-06T00:00:00Z", 1000, ref="refs/pull/042/merge"),
                    make_cache(11, f"go-mod-Linux-{HEX64}", "2026-12-06T00:00:00Z", 1100, ref="refs/pull/0/merge"),
                    make_cache(12, f"go-mod-Linux-{HEX64}", "2026-12-06T00:00:00Z", 1200, ref="refs/pull/4477/merge\n"),
                ]
            }
        ]
        entries = mod.decode_and_validate_pages(json.dumps(raw))
        plan = mod.build_plan(entries, "refs/heads/main", keep=2, keep_deps=1, open_pr_numbers=frozenset({4501}))
        by_group = {g.group: g for g in plan.groups}
        self.assertEqual([e.cache_id for e in by_group["setup-go:Linux:x64"].kept], [2])
        self.assertEqual([e.cache_id for e in by_group["setup-go:Linux:x64"].to_delete], [1])
        self.assertEqual(by_group["closed-pr"].limit, 0)
        self.assertEqual(by_group["closed-pr"].kept, ())
        self.assertEqual([e.cache_id for e in by_group["closed-pr"].to_delete], [6, 5, 4, 3])
        self.assertEqual([e.cache_id for e in plan.open_pr_kept], [7])
        self.assertEqual(plan.ignored_other_ref, 5)
        self.assertEqual(plan.before_count, 7)
        self.assertEqual(plan.before_bytes, 100 + 200 + 300 + 400 + 500 + 600 + 700)
        self.assertEqual(plan.delete_count, 5)
        self.assertEqual(plan.delete_bytes, 100 + 300 + 400 + 500 + 600)
        self.assertEqual(plan.after_count, 2)
        self.assertEqual(plan.after_bytes, 200 + 700)


class TestCLIFlows(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="prune-caches-test-"))
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.bin_dir = self.tmp / "bin"
        self.state_dir = self.tmp / "state"
        self.bin_dir.mkdir()
        self.state_dir.mkdir()
        fake_gh = self.bin_dir / "gh"
        fake_gh.write_text(FAKE_GH, encoding="utf-8")
        fake_gh.chmod(0o755)

    def run_cli(self, cli_args: list[str], config: dict) -> tuple[subprocess.CompletedProcess, list[list[str]]]:
        log_path = self.state_dir / "calls.jsonl"
        if log_path.exists():
            log_path.unlink()
        (self.state_dir / "config.json").write_text(json.dumps(config), encoding="utf-8")
        env = dict(
            os.environ,
            PATH=f"{self.bin_dir}{os.pathsep}{os.environ['PATH']}",
            FAKE_GH_STATE=str(self.state_dir),
        )
        proc = subprocess.run(
            [sys.executable, "-I", str(script_path), *cli_args],
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
        calls = []
        if log_path.exists():
            calls = [json.loads(line) for line in log_path.read_text(encoding="utf-8").splitlines() if line]
        return proc, calls

    def sample_pages(self) -> str:
        return json.dumps(
            [
                {
                    "actions_caches": [
                        make_cache(1, f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40}", "2026-12-10T01:00:00Z", 1000),
                        make_cache(2, f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40_2}", "2026-12-10T02:00:00Z", 2000),
                        make_cache(3, f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40}", "2026-12-10T03:00:00Z", 3000),
                        make_cache(4, f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40_2}", "2026-12-10T04:00:00Z", 4000),
                        make_cache(5, f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40}", "2026-12-10T05:00:00Z", 5000, ref="refs/pull/99/merge"),
                    ]
                },
                {
                    "actions_caches": [
                        make_cache(4, f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40_2}", "2026-12-10T04:00:00Z", 4000),
                        make_cache(6, f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40}", "2026-12-10T00:30:00Z", 500),
                        make_cache(7, f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40}", "2026-12-10T00:15:00Z", 400),
                        make_cache(8, "unrelated-key", "2026-12-01T00:00:00Z", 900),
                    ]
                },
            ]
        )

    def test_dry_run_makes_zero_deletes_and_reports_totals(self):
        proc, calls = self.run_cli(
            ["--repo", "freeside-ai/freeside", "--dry-run"],
            {"list_response": {"rc": 0, "stdout": self.sample_pages(), "stderr": ""}},
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(
            calls,
            [["api", "--paginate", "--slurp", "repos/freeside-ai/freeside/actions/caches?per_page=100&ref=refs%2Fheads%2Fmain"]],
        )
        self.assertIn("total before=7", proc.stdout)
        self.assertIn("planned_delete=4", proc.stdout)
        self.assertIn("projected_after=3", proc.stdout)
        self.assertIn("would-delete id=2", proc.stdout)
        self.assertIn("ref=refs/heads/main", proc.stdout)
        self.assertIn("would-delete id=1", proc.stdout)
        self.assertIn("would-delete id=6", proc.stdout)
        self.assertIn("would-delete id=7", proc.stdout)
        self.assertNotIn("would-delete id=3", proc.stdout)
        self.assertNotIn("would-delete id=4", proc.stdout)
        self.assertNotIn("would-delete id=5", proc.stdout)
        self.assertNotIn("would-delete id=8", proc.stdout)

    def test_live_delete_and_benign_404(self):
        proc, calls = self.run_cli(
            ["--repo", "freeside-ai/freeside"],
            {
                "list_response": {"rc": 0, "stdout": self.sample_pages(), "stderr": ""},
                "delete_responses": {
                    "1": {"rc": 1, "stdout": "", "stderr": "gh: Not Found (HTTP 404)\n"},
                },
            },
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        delete_endpoints = [c[-1] for c in calls[1:]]
        self.assertEqual(
            delete_endpoints,
            [
                "repos/freeside-ai/freeside/actions/caches/2",
                "repos/freeside-ai/freeside/actions/caches/1",
                "repos/freeside-ai/freeside/actions/caches/6",
                "repos/freeside-ai/freeside/actions/caches/7",
            ],
        )
        self.assertIn("already-evicted id=1", proc.stderr)
        self.assertIn("result deleted=3", proc.stdout)
        self.assertIn("already_evicted=1 failed=0", proc.stdout)

    def test_schema_error_aborts_before_any_delete_even_with_fail_open(self):
        for extra in ([], ["--fail-open"]):
            with self.subTest(extra=extra):
                proc, calls = self.run_cli(
                    ["--repo", "freeside-ai/freeside", *extra],
                    {"list_response": {"rc": 0, "stdout": "{bad", "stderr": ""}},
                )
                self.assertEqual(proc.returncode, 1)
                self.assertEqual(len(calls), 1)
                self.assertNotIn("::warning::", proc.stderr)

    def test_transient_list_errors_respect_fail_open(self):
        transient_stderrs = [
            "gh: Internal Server Error (HTTP 500)\n",
            "gh: Bad Gateway (HTTP 502)\n",
            "gh: Too Many Requests (HTTP 429)\n",
            "gh: API rate limit exceeded for user (HTTP 403)\n",
            "error connecting to api.github.com\ncheck your internet connection or https://githubstatus.com\n",
            'Get "https://api.github.com/...": dial tcp: i/o timeout\n',
        ]
        for err in transient_stderrs:
            with self.subTest(err=err.strip(), fail_open=False):
                proc, calls = self.run_cli(
                    ["--repo", "freeside-ai/freeside"],
                    {"list_response": {"rc": 1, "stdout": "", "stderr": err}},
                )
                self.assertEqual(proc.returncode, 1)
                self.assertEqual(len(calls), 1)
                self.assertNotIn("::warning::", proc.stderr)
            with self.subTest(err=err.strip(), fail_open=True):
                proc, calls = self.run_cli(
                    ["--repo", "freeside-ai/freeside", "--fail-open"],
                    {"list_response": {"rc": 1, "stdout": "", "stderr": err}},
                )
                self.assertEqual(proc.returncode, 0)
                self.assertEqual(len(calls), 1)
                self.assertIn("::warning::", proc.stderr)

    def test_auth_list_errors_never_fail_open(self):
        auth_stderrs = [
            "gh: Bad credentials (HTTP 401)\n",
            "gh: Resource not accessible by integration (HTTP 403)\n",
            "gh: upstream said HTTP 500 (HTTP 403)\n",
            "gh: Not Found (HTTP 404)\n",
            "To get started with GitHub CLI, please run: gh auth login\n",
        ]
        for err in auth_stderrs:
            for extra in ([], ["--fail-open"]):
                with self.subTest(err=err.strip(), extra=extra):
                    proc, calls = self.run_cli(
                        ["--repo", "freeside-ai/freeside", *extra],
                        {"list_response": {"rc": 1, "stdout": "", "stderr": err}},
                    )
                    self.assertEqual(proc.returncode, 1)
                    self.assertEqual(len(calls), 1)
                    self.assertNotIn("::warning::", proc.stderr)

    def test_delete_error_stop_conditions_and_fail_open(self):
        proc, calls = self.run_cli(
            ["--repo", "freeside-ai/freeside", "--fail-open"],
            {
                "list_response": {"rc": 0, "stdout": self.sample_pages(), "stderr": ""},
                "delete_responses": {
                    "*": {"rc": 1, "stdout": "", "stderr": "gh: Service Unavailable (HTTP 503)\n"},
                },
            },
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(len(calls), 4)
        self.assertIn("::warning::", proc.stderr)

        proc, calls = self.run_cli(
            ["--repo", "freeside-ai/freeside"],
            {
                "list_response": {"rc": 0, "stdout": self.sample_pages(), "stderr": ""},
                "delete_responses": {
                    "*": {"rc": 1, "stdout": "", "stderr": "gh: Service Unavailable (HTTP 503)\n"},
                },
            },
        )
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(len(calls), 4)
        self.assertNotIn("::warning::", proc.stderr)

        proc, calls = self.run_cli(
            ["--repo", "freeside-ai/freeside", "--fail-open"],
            {
                "list_response": {"rc": 0, "stdout": self.sample_pages(), "stderr": ""},
                "delete_responses": {
                    "2": {"rc": 1, "stdout": "", "stderr": "gh: Too Many Requests (HTTP 429)\n"},
                },
            },
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(len(calls), 2)
        self.assertIn("::warning::", proc.stderr)

        proc, calls = self.run_cli(
            ["--repo", "freeside-ai/freeside", "--fail-open"],
            {
                "list_response": {"rc": 0, "stdout": self.sample_pages(), "stderr": ""},
                "delete_responses": {
                    "2": {"rc": 1, "stdout": "", "stderr": "gh: Resource not accessible by integration (HTTP 403)\n"},
                },
            },
        )
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(len(calls), 2)
        self.assertNotIn("::warning::", proc.stderr)

        proc, calls = self.run_cli(
            ["--repo", "freeside-ai/freeside", "--fail-open"],
            {
                "list_response": {"rc": 0, "stdout": self.sample_pages(), "stderr": ""},
                "delete_responses": {
                    "2": {"rc": 1, "stdout": "", "stderr": "gh: Bad Gateway (HTTP 502)\n"},
                    "1": {"rc": 1, "stdout": "", "stderr": "gh: Bad credentials (HTTP 401)\n"},
                },
            },
        )
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(len(calls), 3)
        self.assertNotIn("::warning::", proc.stderr)

    def test_invalid_cli_flags_always_exit_2(self):
        bad_argvs = [
            ["--keep", "0"],
            ["--keep", "-1"],
            ["--keep", "abc"],
            ["--keep-deps", "0"],
            ["--repo", "no-slash"],
            ["--repo", "../evil"],
            ["--repo", "owner/.."],
            ["--repo", "owner/repo/extra"],
            ["--ref", "main"],
            ["--ref", "refs/"],
            ["--ref", "refs/heads/has space"],
            ["--unknown-flag"],
        ]
        for argv in bad_argvs:
            for extra in ([], ["--fail-open"]):
                with self.subTest(argv=argv + extra):
                    proc, calls = self.run_cli(argv + extra, {})
                    self.assertEqual(proc.returncode, 2)
                    self.assertEqual(calls, [])

    def closed_pr_pages(self) -> str:
        return json.dumps(
            [
                {
                    "actions_caches": [
                        make_cache(1, f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64}", "2026-12-01T00:00:00Z", 100),
                        make_cache(2, f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64_2}", "2026-12-02T00:00:00Z", 200),
                        make_cache(3, f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64}", "2026-12-03T00:00:00Z", 300),
                        make_cache(10, f"daemon-build-v2-Linux-X64-1.27.4-rest-{HEX64}-{HEX40}", "2026-12-04T00:00:00Z", 1000, ref="refs/pull/4477/merge"),
                        make_cache(11, f"go-mod-macOS-{HEX64}", "2026-12-05T00:00:00Z", 2000, ref="refs/pull/4489/merge"),
                        make_cache(12, f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64}", "2026-12-06T00:00:00Z", 3000, ref="refs/pull/4490/merge"),
                        make_cache(13, f"daemon-build-v2-Linux-X64-1.27.4-static-{HEX64}-{HEX40}", "2026-12-07T00:00:00Z", 4000, ref="refs/pull/4501/merge"),
                        make_cache(14, f"go-mod-Linux-{HEX64}", "2026-12-08T00:00:00Z", 5000, ref="refs/heads/feature"),
                    ]
                }
            ]
        )

    def test_swift_pool_retention_dry_run(self):
        hosted = ("macos27-27B52-swiftlang-6.4.2.1.9", "macos28-28A1-swiftlang-6.5.0")
        mini = ("self-hosted-macos-27.2.1-27B52-swiftlang-6.4.2.1.9",
                "self-hosted-macos-28.0-28A1-swiftlang-6.5.0")
        for first, second in ((hosted, mini), (mini, hosted)):
            pages = json.loads(self.closed_pr_pages())
            caches = pages[0]["actions_caches"]
            caches.append(make_cache(15, "unmatched", "2026-12-01T00:00:00Z", 100))
            for cache_id, build, hour in (
                (20, first[0], 1), (21, second[0], 1),
                (22, first[1], 1), (23, first[1], 2),
                (24, second[1], 3), (25, second[1], 4),
            ):
                key = f"swift-build-v3-macOS-ARM64-{build}-{cache_id:040x}"
                caches.append(make_cache(cache_id, key, f"2026-12-10T0{hour}:00:00Z", 100))
            for args, kept, deleted in (
                ([], {22, 23, 24, 25}, {20, 21}),
                (["--keep", "1"], {23, 25}, {20, 21, 22, 24}),
            ):
                proc, calls = self.run_cli(
                    ["--repo", "freeside-ai/freeside", "--prune-closed-prs", "--dry-run", *args],
                    {
                        "list_response": {"rc": 0, "stdout": json.dumps(pages), "stderr": ""},
                        "pulls_response": {"rc": 0, "stdout": json.dumps([[{"number": 4501, "state": "open"}]])},
                    },
                )
                self.assertEqual(proc.returncode, 0, proc.stderr)
                self.assertEqual(len(calls), 2)
                self.assertTrue(all(call[:3] == ["api", "--paginate", "--slurp"] for call in calls))
                proposed = {int(i) for i in re.findall(r"would-delete id=(\d+) ", proc.stdout)}
                self.assertEqual(proposed, deleted | {1, 10, 11, 12})
                self.assertEqual({c["id"] for c in caches} - proposed, kept | {2, 3, 13, 14, 15})
                self.assertIn("unmatched: keep=1", proc.stdout)

    def test_prune_closed_prs_dry_run_and_live_delete(self):
        pulls_ok = json.dumps([[{"number": 4501, "state": "open"}]])
        proc, calls = self.run_cli(
            ["--repo", "freeside-ai/freeside", "--prune-closed-prs", "--dry-run"],
            {
                "list_response": {"rc": 0, "stdout": self.closed_pr_pages(), "stderr": ""},
                "pulls_response": {"rc": 0, "stdout": pulls_ok, "stderr": ""},
            },
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(
            calls,
            [
                ["api", "--paginate", "--slurp", "repos/freeside-ai/freeside/actions/caches?per_page=100"],
                ["api", "--paginate", "--slurp", "repos/freeside-ai/freeside/pulls?state=open&per_page=100"],
            ],
        )
        self.assertIn("  open-pr: keep=1", proc.stdout)
        self.assertIn("  closed-pr: keep=0", proc.stdout)
        self.assertIn("  ignored non-target-ref entries: 1", proc.stdout)
        self.assertIn("would-delete id=1 ", proc.stdout)
        self.assertIn("ref=refs/heads/main", proc.stdout)
        self.assertIn("would-delete id=12 ", proc.stdout)
        self.assertIn("ref=refs/pull/4490/merge", proc.stdout)
        self.assertIn("would-delete id=11 ", proc.stdout)
        self.assertIn("ref=refs/pull/4489/merge", proc.stdout)
        self.assertIn("would-delete id=10 ", proc.stdout)
        self.assertIn("ref=refs/pull/4477/merge", proc.stdout)
        self.assertNotIn("would-delete id=13 ", proc.stdout)
        self.assertNotIn("would-delete id=14 ", proc.stdout)

        proc, calls = self.run_cli(
            ["--repo", "freeside-ai/freeside", "--prune-closed-prs"],
            {
                "list_response": {"rc": 0, "stdout": self.closed_pr_pages(), "stderr": ""},
                "pulls_response": {"rc": 0, "stdout": pulls_ok, "stderr": ""},
            },
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(
            [c[-1] for c in calls[2:]],
            [
                "repos/freeside-ai/freeside/actions/caches/1",
                "repos/freeside-ai/freeside/actions/caches/12",
                "repos/freeside-ai/freeside/actions/caches/11",
                "repos/freeside-ai/freeside/actions/caches/10",
            ],
        )
        self.assertIn("deleted id=12 ", proc.stdout)
        self.assertIn("ref=refs/pull/4490/merge", proc.stdout)
        self.assertIn("result deleted=4", proc.stdout)

    def test_prune_closed_prs_skips_pulls_api_when_no_pr_caches_exist(self):
        only_main = json.dumps(
            [
                {
                    "actions_caches": [
                        make_cache(1, f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64}", "2026-12-01T00:00:00Z", 100),
                        make_cache(2, f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64_2}", "2026-12-02T00:00:00Z", 200),
                        make_cache(3, f"setup-go-Linux-x64-ubuntu24-go-1.27.4-{HEX64}", "2026-12-03T00:00:00Z", 300),
                        make_cache(4, f"go-mod-Linux-{HEX64}", "2026-12-04T00:00:00Z", 400, ref="refs/heads/feature"),
                    ]
                }
            ]
        )
        proc, calls = self.run_cli(
            ["--repo", "freeside-ai/freeside", "--prune-closed-prs"],
            {
                "list_response": {"rc": 0, "stdout": only_main, "stderr": ""},
                "pulls_response": {"rc": 1, "stdout": "", "stderr": "should not be called\n"},
            },
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(
            calls,
            [
                ["api", "--paginate", "--slurp", "repos/freeside-ai/freeside/actions/caches?per_page=100"],
                ["api", "-X", "DELETE", "repos/freeside-ai/freeside/actions/caches/1"],
            ],
        )
        self.assertNotIn("  open-pr:", proc.stdout)

    def test_prune_closed_prs_pulls_schema_error_aborts_before_any_delete(self):
        for payload in ("{bad", "[]", json.dumps([[{"number": 4501, "state": "closed"}]])):
            for extra in ([], ["--fail-open"]):
                with self.subTest(payload=payload, extra=extra):
                    proc, calls = self.run_cli(
                        ["--repo", "freeside-ai/freeside", "--prune-closed-prs", *extra],
                        {
                            "list_response": {"rc": 0, "stdout": self.closed_pr_pages(), "stderr": ""},
                            "pulls_response": {"rc": 0, "stdout": payload, "stderr": ""},
                        },
                    )
                    self.assertEqual(proc.returncode, 1)
                    self.assertEqual(len(calls), 2)
                    self.assertNotIn("::warning::", proc.stderr)

    def test_prune_closed_prs_pulls_auth_and_404_errors_never_fail_open(self):
        for err in (
            "gh: Bad credentials (HTTP 401)\n",
            "gh: Resource not accessible by integration (HTTP 403)\n",
            "gh: Not Found (HTTP 404)\n",
        ):
            for extra in ([], ["--fail-open"]):
                with self.subTest(err=err.strip(), extra=extra):
                    proc, calls = self.run_cli(
                        ["--repo", "freeside-ai/freeside", "--prune-closed-prs", *extra],
                        {
                            "list_response": {"rc": 0, "stdout": self.closed_pr_pages(), "stderr": ""},
                            "pulls_response": {"rc": 1, "stdout": "", "stderr": err},
                        },
                    )
                    self.assertEqual(proc.returncode, 1)
                    self.assertEqual(len(calls), 2)
                    self.assertNotIn("::warning::", proc.stderr)

    def test_prune_closed_prs_pulls_transient_errors_respect_fail_open_without_deleting(self):
        for err in (
            "gh: Internal Server Error (HTTP 500)\n",
            "gh: Too Many Requests (HTTP 429)\n",
            "gh: API rate limit exceeded for user (HTTP 403)\n",
            'Get "https://api.github.com/...": dial tcp: i/o timeout\n',
        ):
            with self.subTest(err=err.strip(), fail_open=False):
                proc, calls = self.run_cli(
                    ["--repo", "freeside-ai/freeside", "--prune-closed-prs"],
                    {
                        "list_response": {"rc": 0, "stdout": self.closed_pr_pages(), "stderr": ""},
                        "pulls_response": {"rc": 1, "stdout": "", "stderr": err},
                    },
                )
                self.assertEqual(proc.returncode, 1)
                self.assertEqual(len(calls), 2)
                self.assertNotIn("::warning::", proc.stderr)
            with self.subTest(err=err.strip(), fail_open=True):
                proc, calls = self.run_cli(
                    ["--repo", "freeside-ai/freeside", "--prune-closed-prs", "--fail-open"],
                    {
                        "list_response": {"rc": 0, "stdout": self.closed_pr_pages(), "stderr": ""},
                        "pulls_response": {"rc": 1, "stdout": "", "stderr": err},
                    },
                )
                self.assertEqual(proc.returncode, 0)
                self.assertEqual(len(calls), 2)
                self.assertIn("::warning::", proc.stderr)


class TestWorkflowGuards(unittest.TestCase):
    def test_workflows_grant_only_the_listed_permissions(self):
        grants = set()
        for file, workflow in WORKFLOWS.items():
            blocks = {"top level": workflow.get("permissions")} | {
                name: job["permissions"] for name, job in workflow["jobs"].items() if "permissions" in job
            }
            for name, permissions in blocks.items():
                with self.subTest(file=file, block=name):
                    self.assertIsInstance(permissions, dict)
                    grants |= {(file, name, scope, access) for scope, access in permissions.items()
                               if access != "none" and (scope, access) != ("contents", "read")}
        self.assertEqual(grants, EXTRA_GRANTS)

    def test_prune_workflow_runs_only_for_main_and_keeps_no_credentials(self):
        declared = PRUNE_WORKFLOW.get("true", PRUNE_WORKFLOW.get("on"))
        self.assertEqual(set(declared), {"push"})
        self.assertEqual(set(declared["push"]), {"branches"})
        self.assertIn(declared["push"]["branches"], ("main", ["main"]))
        self.assertIs(PRUNE_WORKFLOW["concurrency"]["cancel-in-progress"], False)
        for name, job in PRUNE_WORKFLOW["jobs"].items():
            with self.subTest(job=name):
                condition = re.sub(r"^\$\{\{|\}\}$|\s", "", job["if"])
                self.assertEqual(condition, "github.ref=='refs/heads/main'")
                self.assertTrue([step for step in job["steps"] if re.search(
                    r"^[^#\n]*scripts/prune-actions-caches\.py\b[^#\n]*\s--prune-closed-prs\b",
                    step.get("run", "").replace("\\\n", " "), re.MULTILINE)])
        checkouts = [step for file, _, step in steps_using("actions/checkout") if file == "actions-cache-prune.yml"]
        self.assertTrue(checkouts)
        for step in checkouts:
            self.assertIs(step["with"]["persist-credentials"], False)

    def test_setup_go_never_writes_its_own_cache(self):
        steps = list(steps_using("actions/setup-go"))
        self.assertTrue(steps)
        for file, job, step in steps:
            with self.subTest(file=file, job=job):
                self.assertIn(step.get("with", {}).get("cache"), (False, "false"))

    def test_every_cache_key_matches_a_prune_rule(self):
        steps = list(steps_using("actions/cache"))
        self.assertTrue(steps)
        for file, job, step in steps:
            key = step["with"]["key"]
            with self.subTest(file=file, job=job, key=key):
                prefix = key.split("${{", 1)[0]
                if not prefix:
                    self.assertRegex(key, r"^\$\{\{\s*steps\.[\w-]+\.outputs\.cache-primary-key\s*\}\}$")
                    continue
                self.assertIn(prefix, mod.PRUNE_RULE_PREFIXES)
                mini = file == "app-ci.yml"
                group = mod.classify_key(
                    render_cache_key_template(key, "self-hosted-macos-27.2.1" if mini else "macos27"))
                self.assertIsNotNone(group)
                if prefix == "swift-build-v3-":
                    pool = "self-hosted" if mini else "hosted"
                    self.assertEqual(group, (f"swift-build-v3:Linux:X64:{pool}", "sha"))


unittest.main(argv=["test-prune-actions-caches"], verbosity=2)
PY
