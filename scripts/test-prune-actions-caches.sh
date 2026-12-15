#!/usr/bin/env bash
# test-prune-actions-caches.sh — hermetic tests for scripts/prune-actions-caches.py
# and fail-closed workflow permission and cache-key prefix guards across
# .github/workflows/. Needs python3; no network and no real gh calls.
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

UNPRUNED_KEY_PREFIXES = frozenset()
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


def strip_yaml_scalar(raw: str) -> str:
    value = raw.strip()
    in_single = False
    in_double = False
    for index, ch in enumerate(value):
        if ch == "'" and not in_double:
            in_single = not in_single
        elif ch == '"' and not in_single:
            in_double = not in_double
        elif ch == "#" and not in_single and not in_double and (index == 0 or value[index - 1].isspace()):
            value = value[:index].strip()
            break
    if len(value) >= 2 and value[0] == value[-1] and value[0] in ("'", '"'):
        return value[1:-1]
    return value


def extract_top_level_blocks(text: str) -> dict[str, list[str]]:
    blocks: dict[str, list[str]] = {}
    current_key = None
    for raw_line in text.splitlines():
        if not raw_line.strip() or raw_line.lstrip().startswith("#"):
            continue
        indent = len(raw_line) - len(raw_line.lstrip(" "))
        if indent == 0:
            match = re.match(r"^([A-Za-z0-9_-]+)\s*:(.*)$", raw_line)
            if match is None:
                raise ValueError(f"unrecognized top-level YAML line: {raw_line!r}")
            key = match.group(1)
            if key in blocks:
                raise ValueError(f"duplicate top-level YAML key: {key!r}")
            current_key = key
            rest = match.group(2).strip()
            blocks[key] = [rest] if rest else []
        else:
            if current_key is None:
                raise ValueError(f"indented line before top-level key: {raw_line!r}")
            blocks[current_key].append(raw_line)
    return blocks


def parse_mapping_lines(lines: list[str], expected_indent: int) -> dict[str, list[str]]:
    mapping: dict[str, list[str]] = {}
    current_key = None
    for raw_line in lines:
        if not raw_line.strip() or raw_line.lstrip().startswith("#"):
            continue
        indent = len(raw_line) - len(raw_line.lstrip(" "))
        if indent < expected_indent:
            raise ValueError(f"unexpected indentation in mapping: {raw_line!r}")
        if indent == expected_indent:
            match = re.match(r"^([A-Za-z0-9_-]+)\s*:(.*)$", raw_line[indent:])
            if match is None:
                raise ValueError(f"expected mapping key: {raw_line!r}")
            key = match.group(1)
            if key in mapping:
                raise ValueError(f"duplicate YAML key: {key!r}")
            current_key = key
            rest = match.group(2).strip()
            mapping[key] = [rest] if rest else []
        else:
            if current_key is None:
                raise ValueError(f"indented line before mapping key: {raw_line!r}")
            mapping[current_key].append(raw_line)
    return mapping


def parse_inline_or_block_perms(lines: list[str]) -> dict[str, str]:
    if not lines:
        raise ValueError("empty permissions block")
    if len(lines) == 1 and lines[0].startswith("{") and lines[0].endswith("}"):
        inner = lines[0][1:-1].strip()
        if not inner:
            return {}
        perms: dict[str, str] = {}
        for part in inner.split(","):
            if ":" not in part:
                raise ValueError(f"malformed inline permission: {part!r}")
            k, v = part.split(":", 1)
            perms[strip_yaml_scalar(k)] = strip_yaml_scalar(v)
        return perms
    if len(lines) == 1 and not lines[0].startswith(" "):
        raise ValueError(f"unsupported scalar permissions value: {lines[0]!r}")
    indents = [len(l) - len(l.lstrip(" ")) for l in lines if l.strip() and not l.lstrip().startswith("#")]
    if not indents:
        raise ValueError("empty permissions block")
    base_indent = min(indents)
    mapped = parse_mapping_lines(lines, base_indent)
    result: dict[str, str] = {}
    for k, vals in mapped.items():
        if len(vals) != 1:
            raise ValueError(f"unexpected nested permission value for {k!r}")
        result[k] = strip_yaml_scalar(vals[0])
    return result


def parse_branch_list(lines: list[str]) -> list[str]:
    if not lines:
        raise ValueError("empty branches list")
    if len(lines) == 1 and lines[0].startswith("[") and lines[0].endswith("]"):
        inner = lines[0][1:-1].strip()
        if not inner:
            return []
        return [strip_yaml_scalar(item) for item in inner.split(",")]
    branches: list[str] = []
    for raw_line in lines:
        stripped = raw_line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if not stripped.startswith("- "):
            raise ValueError(f"expected branch list item: {raw_line!r}")
        branches.append(strip_yaml_scalar(stripped[2:]))
    return branches


def check_workflow_permissions(workflows_dir: Path) -> list[str]:
    errors: list[str] = []
    files = sorted(workflows_dir.glob("*.y*ml"))
    if not files:
        return [f"no workflow files found in {workflows_dir}"]
    forbidden = re.compile(r"actions['\"]?\s*:\s*['\"]?write|write-all", re.IGNORECASE)
    for wf in files:
        text = wf.read_text(encoding="utf-8")
        if not re.search(r"^permissions\s*:", text, re.MULTILINE):
            errors.append(f"{wf.name}: missing top-level permissions declaration")
        if wf.name != "actions-cache-prune.yml" and forbidden.search(text):
            errors.append(f"{wf.name}: forbidden actions:write or write-all reference")
    return errors


def check_prune_workflow(prune_path: Path) -> list[str]:
    errors: list[str] = []
    if not prune_path.is_file():
        return [f"missing workflow {prune_path}"]
    text = prune_path.read_text(encoding="utf-8")
    try:
        top = extract_top_level_blocks(text)
    except ValueError as exc:
        return [f"{prune_path.name}: {exc}"]

    if "on" not in top:
        errors.append("missing top-level on:")
    else:
        on_lines = top["on"]
        if not on_lines or not on_lines[0].startswith(" "):
            errors.append(f"on: must be a block mapping with only push, got {on_lines!r}")
        else:
            try:
                on_indent = min(len(l) - len(l.lstrip(" ")) for l in on_lines)
                on_map = parse_mapping_lines(on_lines, on_indent)
            except ValueError as exc:
                errors.append(f"invalid on: mapping: {exc}")
                on_map = {}
            if set(on_map) != {"push"}:
                errors.append(f"on: must contain only push, got {sorted(on_map)}")
            else:
                push_lines = on_map["push"]
                if not push_lines or not push_lines[0].startswith(" "):
                    errors.append("on.push must declare branches: [main]")
                else:
                    try:
                        push_indent = min(len(l) - len(l.lstrip(" ")) for l in push_lines)
                        push_map = parse_mapping_lines(push_lines, push_indent)
                    except ValueError as exc:
                        errors.append(f"invalid on.push mapping: {exc}")
                        push_map = {}
                    if set(push_map) != {"branches"}:
                        errors.append(f"on.push must declare only branches, got {sorted(push_map)}")
                    else:
                        try:
                            branches = parse_branch_list(push_map["branches"])
                        except ValueError as exc:
                            errors.append(f"invalid on.push.branches: {exc}")
                            branches = []
                        if branches != ["main"]:
                            errors.append(f"on.push.branches must be ['main'], got {branches!r}")

    if "permissions" not in top:
        errors.append("missing top-level permissions:")
    else:
        try:
            top_perms = parse_inline_or_block_perms(top["permissions"])
        except ValueError as exc:
            errors.append(f"invalid top-level permissions: {exc}")
            top_perms = {}
        if top_perms != {"contents": "read"}:
            errors.append(f"top-level permissions must be contents: read only, got {top_perms!r}")

    if "concurrency" not in top or not top["concurrency"]:
        errors.append("missing top-level concurrency:")
    else:
        try:
            conc_indent = min(len(l) - len(l.lstrip(" ")) for l in top["concurrency"])
            conc_map = parse_mapping_lines(top["concurrency"], conc_indent)
        except ValueError as exc:
            errors.append(f"invalid concurrency mapping: {exc}")
            conc_map = {}
        cip = conc_map.get("cancel-in-progress")
        if not cip or strip_yaml_scalar(cip[0]) != "false":
            errors.append("concurrency must set cancel-in-progress: false")

    if "jobs" not in top or not top["jobs"]:
        errors.append("missing jobs:")
        return errors

    try:
        jobs_indent = min(len(l) - len(l.lstrip(" ")) for l in top["jobs"])
        jobs_map = parse_mapping_lines(top["jobs"], jobs_indent)
    except ValueError as exc:
        errors.append(f"invalid jobs mapping: {exc}")
        return errors

    if not jobs_map:
        errors.append("no jobs declared")
        return errors

    for job_name, job_lines in jobs_map.items():
        try:
            job_indent = min(len(l) - len(l.lstrip(" ")) for l in job_lines)
            job_map = parse_mapping_lines(job_lines, job_indent)
        except ValueError as exc:
            errors.append(f"job {job_name}: invalid mapping: {exc}")
            continue

        if_lines = job_map.get("if")
        if not if_lines or strip_yaml_scalar(if_lines[0]) != "github.ref == 'refs/heads/main'":
            errors.append(f"job {job_name}: missing if: github.ref == 'refs/heads/main'")

        if "permissions" not in job_map:
            errors.append(f"job {job_name}: missing job-level permissions")
        else:
            try:
                job_perms = parse_inline_or_block_perms(job_map["permissions"])
            except ValueError as exc:
                errors.append(f"job {job_name}: invalid permissions: {exc}")
                job_perms = {}
            if job_perms != {"contents": "read", "pull-requests": "read", "actions": "write"}:
                errors.append(
                    f"job {job_name}: permissions must be contents: read, pull-requests: read, and actions: write, got {job_perms!r}"
                )

        step_lines = job_map.get("steps", [])
        checkout_steps = []
        current_step: list[str] = []
        for raw_line in step_lines:
            if re.match(r"^\s*-\s+", raw_line):
                if current_step:
                    checkout_steps.append(current_step)
                current_step = [raw_line]
            elif current_step:
                current_step.append(raw_line)
        if current_step:
            checkout_steps.append(current_step)

        found_checkout = False
        found_prune_step = False
        for step in checkout_steps:
            step_text = "\n".join(step)
            if re.search(r"uses\s*:\s*['\"]?actions/checkout@", step_text):
                found_checkout = True
                if not re.search(r"uses\s*:\s*['\"]?actions/checkout@v4(?:\s|$|['\"])", step_text):
                    errors.append(f"job {job_name}: checkout step must use actions/checkout@v4")
                if not re.search(r"^\s*persist-credentials\s*:\s*false\s*$", step_text, re.MULTILINE):
                    errors.append(f"job {job_name}: actions/checkout@v4 missing persist-credentials: false")
            first = step[0]
            dash_match = re.match(r"^(\s*-\s+)", first)
            if dash_match is not None:
                key_indent = len(dash_match.group(1))
                normalized = [" " * key_indent + first[key_indent:], *step[1:]]
                try:
                    step_map = parse_mapping_lines(normalized, key_indent)
                except ValueError as exc:
                    errors.append(f"job {job_name}: invalid step mapping: {exc}")
                    continue
                run_lines = step_map.get("run")
                if run_lines:
                    active_run = "\n".join(strip_yaml_scalar(line) for line in run_lines)
                    if "scripts/prune-actions-caches.py" in active_run:
                        found_prune_step = True
                        if not re.search(r"(?:^|\s)--prune-closed-prs(?:\s|$)", active_run):
                            errors.append(f"job {job_name}: prune step must pass --prune-closed-prs")
        if not found_checkout:
            errors.append(f"job {job_name}: missing actions/checkout@v4 step")
        if not found_prune_step:
            errors.append(f"job {job_name}: missing scripts/prune-actions-caches.py step")

    return errors


def check_setup_go_cache_disabled(workflows_dir: Path) -> list[str]:
    errors: list[str] = []
    files = sorted(workflows_dir.glob("*.y*ml"))
    if not files:
        return [f"no workflow files found in {workflows_dir}"]
    setup_go_re = re.compile(r"^\s*(?:-\s+)?uses\s*:\s*(.+)$")
    for wf in files:
        lines = wf.read_text(encoding="utf-8").splitlines()
        setup_go_lines = [
            idx
            for idx, raw_line in enumerate(lines)
            if not raw_line.lstrip().startswith("#")
            and (m := setup_go_re.match(raw_line)) is not None
            and strip_yaml_scalar(m.group(1)).startswith("actions/setup-go@")
        ]
        if not setup_go_lines:
            continue
        step_blocks: list[tuple[int, int, list[str]]] = []
        i = 0
        while i < len(lines):
            raw_line = lines[i]
            m = re.match(r"^(\s*)-\s+", raw_line)
            if m is None or raw_line.lstrip().startswith("#"):
                i += 1
                continue
            dash_indent = len(m.group(1))
            block_start = i
            block = [raw_line]
            i += 1
            while i < len(lines):
                nxt = lines[i]
                if not nxt.strip() or nxt.lstrip().startswith("#"):
                    block.append(nxt)
                    i += 1
                    continue
                nxt_indent = len(nxt) - len(nxt.lstrip(" "))
                if nxt_indent <= dash_indent:
                    break
                block.append(nxt)
                i += 1
            step_blocks.append((block_start, i - 1, block))
        checked_lines: set[int] = set()
        for start, end, block in step_blocks:
            matched_line = next((ln for ln in setup_go_lines if start <= ln <= end), None)
            if matched_line is None:
                continue
            checked_lines.add(matched_line)
            first = block[0]
            dash_match = re.match(r"^(\s*-\s+)", first)
            assert dash_match is not None
            key_indent = len(dash_match.group(1))
            normalized = [" " * key_indent + first[key_indent:], *block[1:]]
            try:
                step_map = parse_mapping_lines(normalized, key_indent)
            except ValueError as exc:
                errors.append(f"{wf.name}:{matched_line + 1}: invalid setup-go step: {exc}")
                continue
            with_lines = step_map.get("with")
            if not with_lines:
                errors.append(f"{wf.name}:{matched_line + 1}: actions/setup-go step missing with.cache: false")
                continue
            if len(with_lines) == 1 and with_lines[0].startswith("{") and with_lines[0].endswith("}"):
                try:
                    with_vals = parse_inline_or_block_perms(with_lines)
                except ValueError as exc:
                    errors.append(f"{wf.name}:{matched_line + 1}: invalid with mapping: {exc}")
                    continue
                cache_val = with_vals.get("cache")
            else:
                non_empty = [l for l in with_lines if l.strip() and not l.lstrip().startswith("#")]
                if not non_empty:
                    errors.append(f"{wf.name}:{matched_line + 1}: actions/setup-go step missing with.cache: false")
                    continue
                with_indent = min(len(l) - len(l.lstrip(" ")) for l in non_empty)
                try:
                    with_map = parse_mapping_lines(with_lines, with_indent)
                except ValueError as exc:
                    errors.append(f"{wf.name}:{matched_line + 1}: invalid with mapping: {exc}")
                    continue
                cache_entries = with_map.get("cache")
                cache_val = strip_yaml_scalar(cache_entries[0]) if cache_entries and len(cache_entries) == 1 else None
            if cache_val != "false":
                errors.append(
                    f"{wf.name}:{matched_line + 1}: actions/setup-go must set cache: false, got {cache_val!r}"
                )
        for unvisited in sorted(set(setup_go_lines) - checked_lines):
            errors.append(f"{wf.name}:{unvisited + 1}: actions/setup-go outside parsed step block")
    return errors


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


def check_cache_key_prefixes(
    workflows_dir: Path,
    covered_prefixes: frozenset[str],
    unpruned_prefixes: frozenset[str],
) -> list[str]:
    errors: list[str] = []
    allowed = covered_prefixes | unpruned_prefixes
    primary_key_re = re.compile(
        r"^\$\{\{\s*steps\.[A-Za-z0-9_-]+\.outputs\.cache-primary-key\s*\}\}$"
    )
    files = sorted(workflows_dir.glob("*.y*ml"))
    if not files:
        return [f"no workflow files found in {workflows_dir}"]
    for wf in files:
        for line_no, raw_line in enumerate(wf.read_text(encoding="utf-8").splitlines(), 1):
            if raw_line.lstrip().startswith("#"):
                continue
            match = re.match(r"^\s*(?:-\s*)?key\s*:\s*(.+)$", raw_line)
            if match is None:
                continue
            value = strip_yaml_scalar(match.group(1))
            prefix = value.split("${{", 1)[0]
            if not prefix:
                if not primary_key_re.fullmatch(value):
                    errors.append(
                        f"{wf.name}:{line_no}: dynamic cache key without literal prefix: {value!r}"
                    )
                continue
            if prefix not in allowed:
                errors.append(
                    f"{wf.name}:{line_no}: uncovered cache key prefix {prefix!r}"
                )
                continue
            if prefix in covered_prefixes:
                try:
                    mini = wf.name == "app-ci.yml"
                    rendered = render_cache_key_template(value, "self-hosted-macos-27.2.1" if mini else "macos27")
                    if prefix == "swift-build-v3-":
                        pool = "self-hosted" if mini else "hosted"
                        if mod.classify_key(rendered) != (f"swift-build-v3:Linux:X64:{pool}", "sha"):
                            errors.append(f"{wf.name}:{line_no}: expected {pool} Swift build")
                except ValueError as exc:
                    errors.append(f"{wf.name}:{line_no}: {exc}")
                    continue
                if mod.classify_key(rendered) is None:
                    errors.append(
                        f"{wf.name}:{line_no}: rendered cache key does not match any prune rule: {rendered!r}"
                    )
    return errors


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


class TestWorkflowAndPrefixGuards(unittest.TestCase):
    def test_live_repo_workflows_pass_all_guards(self):
        workflows_dir = root / ".github/workflows"
        self.assertEqual(check_workflow_permissions(workflows_dir), [])
        self.assertEqual(check_prune_workflow(workflows_dir / "actions-cache-prune.yml"), [])
        self.assertEqual(check_setup_go_cache_disabled(workflows_dir), [])
        self.assertEqual(
            check_cache_key_prefixes(workflows_dir, mod.PRUNE_RULE_PREFIXES, UNPRUNED_KEY_PREFIXES),
            [],
        )

    def test_negative_self_tests_for_workflow_permission_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            wf_dir = Path(tmp)
            good_prune = (root / ".github/workflows/actions-cache-prune.yml").read_text(encoding="utf-8")
            (wf_dir / "actions-cache-prune.yml").write_text(good_prune, encoding="utf-8")
            (wf_dir / "other.yml").write_text("name: other\npermissions:\n  contents: read\n", encoding="utf-8")
            self.assertEqual(check_workflow_permissions(wf_dir), [])

            for bad_other in [
                "name: bad\npermissions:\n  contents: read\n  actions: write\n",
                "name: bad\npermissions:\n  contents: read\n# actions: write\n",
                "name: bad\npermissions:\n  'actions': \"write\"\n",
                "name: bad\npermissions: write-all\n",
                "name: bad\njobs:\n  x:\n    runs-on: ubuntu-latest\n",
            ]:
                with self.subTest(bad_other=bad_other):
                    (wf_dir / "other.yml").write_text(bad_other, encoding="utf-8")
                    self.assertTrue(check_workflow_permissions(wf_dir))

    def test_negative_self_tests_for_prune_workflow_guard(self):
        good = (root / ".github/workflows/actions-cache-prune.yml").read_text(encoding="utf-8")
        mutations = [
            good.replace("branches: [main]", "branches: [main]\n  workflow_dispatch:"),
            good.replace("branches: [main]", "branches: [main]\n  schedule:\n    - cron: '0 0 * * *'"),
            good.replace("branches: [main]", "branches: [main]\n  pull_request:"),
            good.replace("branches: [main]", "branches: [main, release]"),
            good.replace("permissions:\n  contents: read\n", "permissions:\n  contents: read\n  actions: write\n", 1),
            good.replace("    if: github.ref == 'refs/heads/main'\n", ""),
            good.replace("      actions: write\n", ""),
            good.replace("      pull-requests: read\n", ""),
            good.replace("      pull-requests: read\n", "      pull-requests: write\n"),
            good.replace(" --prune-closed-prs", ""),
            good.replace(
                '        run: python3 -I scripts/prune-actions-caches.py --repo "$REPO" --prune-closed-prs --fail-open',
                '        # previously passed --prune-closed-prs\n        run: python3 -I scripts/prune-actions-caches.py --repo "$REPO" --fail-open',
            ),
            good.replace("          persist-credentials: false\n", ""),
            good.replace("  cancel-in-progress: false\n", "  cancel-in-progress: true\n"),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            for index, mutated in enumerate(mutations):
                with self.subTest(mutation=index):
                    self.assertNotEqual(mutated, good)
                    target = Path(tmp) / f"bad-{index}.yml"
                    target.write_text(mutated, encoding="utf-8")
                    self.assertTrue(check_prune_workflow(target))

    def test_negative_self_tests_for_setup_go_cache_disabled_guard(self):
        with tempfile.TemporaryDirectory() as tmp:
            wf_dir = Path(tmp)
            (wf_dir / "good.yml").write_text(
                "jobs:\n"
                "  a:\n"
                "    steps:\n"
                "      - uses: actions/setup-go@v5\n"
                "        with:\n"
                "          go-version-file: daemon/go.mod\n"
                "          cache: false\n"
                "      - name: Set up Go\n"
                "        uses: actions/setup-go@v5\n"
                "        with:\n"
                "          go-version-file: daemon/go.mod\n"
                "          cache: false\n",
                encoding="utf-8",
            )
            self.assertEqual(check_setup_go_cache_disabled(wf_dir), [])

            for bad_wf in [
                "jobs:\n  a:\n    steps:\n      - uses: actions/setup-go@v5\n        with:\n          go-version-file: daemon/go.mod\n          cache-dependency-path: daemon/go.sum\n",
                "jobs:\n  a:\n    steps:\n      - uses: actions/setup-go@v5\n        with:\n          go-version-file: daemon/go.mod\n          cache: true\n",
                "jobs:\n  a:\n    steps:\n      - name: Go\n        uses: actions/setup-go@v5\n        with:\n          go-version-file: daemon/go.mod\n          cache: 'true'\n",
                "jobs:\n  a:\n    steps:\n      - uses: actions/setup-go@v5\n",
                "jobs:\n  a:\n    steps:\n      - uses: 'actions/setup-go@v5' # pin\n        with:\n          go-version-file: daemon/go.mod\n",
            ]:
                with self.subTest(bad_wf=bad_wf):
                    (wf_dir / "bad.yml").write_text(bad_wf, encoding="utf-8")
                    self.assertTrue(check_setup_go_cache_disabled(wf_dir))

    def test_negative_self_tests_for_cache_key_prefix_guard(self):
        with tempfile.TemporaryDirectory() as tmp:
            wf_dir = Path(tmp)
            (wf_dir / "good.yml").write_text(
                "steps:\n"
                "  - uses: actions/cache/restore@v4\n"
                "    with:\n"
                "      key: go-mod-${{ runner.os }}-${{ hashFiles('daemon/go.sum') }}\n"
                "  - uses: actions/cache/save@v4\n"
                "    with:\n"
                "      key: ${{ steps.go-mod.outputs.cache-primary-key }}\n",
                encoding="utf-8",
            )
            self.assertEqual(
                check_cache_key_prefixes(wf_dir, mod.PRUNE_RULE_PREFIXES, UNPRUNED_KEY_PREFIXES),
                [],
            )

            for bad_key in [
                "key: brand-new-cache-v1-${{ github.sha }}",
                "key: go-mod-v2-${{ runner.os }}-${{ hashFiles('daemon/go.sum') }}",
                "key: daemon-build-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.go.outputs.go-version }}-static-${{ hashFiles('daemon/go.sum') }}-${{ github.sha }}-extra",
                "key: ${{ env.DYNAMIC_CACHE_KEY }}",
            ]:
                with self.subTest(bad_key=bad_key):
                    (wf_dir / "bad.yml").write_text(f"steps:\n  - with:\n      {bad_key}\n", encoding="utf-8")
                    self.assertTrue(
                        check_cache_key_prefixes(wf_dir, mod.PRUNE_RULE_PREFIXES, UNPRUNED_KEY_PREFIXES)
                    )

            (wf_dir / "bad.yml").write_text(
                "steps:\n  - with:\n      key: explicit-unpruned-${{ hashFiles('x') }}\n",
                encoding="utf-8",
            )
            self.assertEqual(
                check_cache_key_prefixes(
                    wf_dir,
                    mod.PRUNE_RULE_PREFIXES,
                    frozenset({"explicit-unpruned-"}),
                ),
                [],
            )


unittest.main(argv=["test-prune-actions-caches"], verbosity=2)
PY
