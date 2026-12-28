#!/usr/bin/env python3

import argparse
import fnmatch
import json
import os
from pathlib import Path
import re
import subprocess
import sys

SKIP_DIRS = frozenset({".git", ".build", "node_modules"})
RAW_MUTATION_RE = re.compile(r"\bUPDATE\s+\w+\s+SET\b|\bDELETE\s+FROM\b")
PROMPT_PROSE_THRESHOLD = 3
STORE_DIR = "daemon/internal/store"
DIGEST_DIR = "app/Tests/FreesideCoreTests/Resources"
DIGEST_GLOB = "ScreenshotDigests*.json"
TIER_A_MARKER = ": Tier A: entry"
BASELINE_KEYS = frozenset({
    "claims_clauses_files",
    "store_raw_mutation_tests",
    "store_row_inconsistent",
    "store_test_subjects",
    "prompt_prose_tests",
    "screenshot_digests",
})


def is_plain_int(value):
    return isinstance(value, int) and not isinstance(value, bool)


def production_sibling(rel_path):
    if rel_path.endswith("_internal_test.go"):
        return rel_path[: -len("_internal_test.go")] + ".go"
    if rel_path.endswith("_test.go"):
        return rel_path[: -len("_test.go")] + ".go"
    return rel_path


def production_subject(root, rel_path, declared_subjects):
    sibling = production_sibling(rel_path)
    if (root / sibling).is_file():
        return sibling
    declared = declared_subjects.get(rel_path)
    if declared is not None and (root / declared).is_file():
        return declared
    return None


def parse_tier_a_paths(output):
    tier_a = set()
    for line in output.splitlines():
        if TIER_A_MARKER in line:
            tier_a.add(line.split(TIER_A_MARKER, 1)[0])
    return tier_a


def lookup_tier_a(root, script_dir, paths):
    if not paths:
        return set()
    lookup_script = script_dir / "tier-a-lookup.sh"
    proc = subprocess.run(
        ["bash", str(lookup_script), "--root", str(root), *paths],
        capture_output=True,
        text=True,
        check=False,
    )
    if proc.returncode != 0:
        detail = proc.stderr.strip() or proc.stdout.strip() or f"exit {proc.returncode}"
        raise RuntimeError(f"tier-a-lookup.sh failed: {detail}")
    return parse_tier_a_paths(proc.stdout)


def should_descend(parent, dirname):
    if dirname in SKIP_DIRS:
        return False
    return not os.path.lexists(os.path.join(parent, dirname, ".git"))


def scan_tree(root):
    claims_clauses = []
    raw_mutation_candidates = []
    row_inconsistent_candidates = {}
    go_tests = []
    screenshot_digests = 0

    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = sorted(d for d in dirnames if should_descend(dirpath, d))
        rel_dir = Path(dirpath).relative_to(root).as_posix()
        for name in sorted(filenames):
            rel = name if rel_dir == "." else f"{rel_dir}/{name}"
            full_path = Path(dirpath) / name

            if fnmatch.fnmatchcase(name, "*_claims_test.go") or fnmatch.fnmatchcase(
                name, "*clauses*_test.go"
            ):
                claims_clauses.append(rel)

            if name.endswith("_test.go"):
                go_tests.append(rel)
                if rel_dir == STORE_DIR:
                    text = full_path.read_text(encoding="utf-8", errors="replace")
                    if RAW_MUTATION_RE.search(text):
                        raw_mutation_candidates.append(rel)
            elif rel_dir == STORE_DIR and name.endswith(".go"):
                text = full_path.read_text(encoding="utf-8", errors="replace")
                inconsistent_count = text.count("errRowInconsistent")
                if inconsistent_count > 0:
                    row_inconsistent_candidates[rel] = inconsistent_count
            elif rel_dir == DIGEST_DIR and fnmatch.fnmatchcase(name, DIGEST_GLOB):
                data = json.loads(full_path.read_text(encoding="utf-8"))
                if not isinstance(data, dict):
                    raise ValueError(f"{rel} is not a JSON object")
                screenshot_digests += len(data)

    return (
        sorted(claims_clauses),
        sorted(raw_mutation_candidates),
        dict(sorted(row_inconsistent_candidates.items())),
        go_tests,
        screenshot_digests,
    )


def count_prompt_prose(root, script_dir, go_tests):
    if not go_tests:
        return {}
    proc = subprocess.run(
        ["go", "run", "count-prompt-prose.go", str(root.resolve())],
        cwd=script_dir,
        input=json.dumps(go_tests),
        capture_output=True,
        text=True,
        check=False,
    )
    if proc.returncode != 0:
        raise RuntimeError(f"count-prompt-prose.go failed: {proc.stderr.strip()}")
    return {
        path: count
        for path, count in sorted(json.loads(proc.stdout).items())
        if count >= PROMPT_PROSE_THRESHOLD
    }


def measure_state(root, script_dir, declared_subjects):
    (
        claims_clauses,
        raw_mutation_candidates,
        row_inconsistent_candidates,
        go_tests,
        screenshot_digests,
    ) = scan_tree(root)

    subjects = {
        p: production_subject(root, p, declared_subjects)
        for p in raw_mutation_candidates
    }
    lookup_paths = sorted(
        {subject for subject in subjects.values() if subject is not None}
        | set(row_inconsistent_candidates)
    )
    tier_a = lookup_tier_a(root, script_dir, lookup_paths)

    store_raw_mutation_tests = sorted(
        p for p, subject in subjects.items() if subject not in tier_a
    )
    store_test_subjects = {
        p: subject
        for p, subject in subjects.items()
        if subject is not None and subject != production_sibling(p)
    }
    store_row_inconsistent = {
        p: c for p, c in row_inconsistent_candidates.items() if p not in tier_a
    }

    return {
        "claims_clauses_files": claims_clauses,
        "prompt_prose_tests": count_prompt_prose(root, script_dir, go_tests),
        "screenshot_digests": screenshot_digests,
        "store_raw_mutation_tests": store_raw_mutation_tests,
        "store_row_inconsistent": store_row_inconsistent,
        "store_test_subjects": store_test_subjects,
    }


def validate_baseline(data):
    if not isinstance(data, dict):
        raise ValueError("baseline must be a JSON object")
    if set(data) != BASELINE_KEYS:
        missing = sorted(BASELINE_KEYS - set(data))
        extra = sorted(set(data) - BASELINE_KEYS)
        raise ValueError(f"baseline keys mismatch (missing={missing}, extra={extra})")
    for list_key in ("claims_clauses_files", "store_raw_mutation_tests"):
        value = data[list_key]
        if not isinstance(value, list) or not all(isinstance(x, str) for x in value):
            raise ValueError(f"baseline {list_key} must be a list of strings")
    for map_key in ("store_row_inconsistent", "prompt_prose_tests"):
        value = data[map_key]
        if not isinstance(value, dict) or not all(
            isinstance(k, str) and is_plain_int(v) and v >= 0 for k, v in value.items()
        ):
            raise ValueError(f"baseline {map_key} must map strings to non-negative integers")
    subjects = data["store_test_subjects"]
    if not isinstance(subjects, dict) or not all(
        isinstance(v, str) for v in subjects.values()
    ):
        raise ValueError("baseline store_test_subjects must map strings to strings")
    digests = data["screenshot_digests"]
    if not is_plain_int(digests) or digests < 0:
        raise ValueError("baseline screenshot_digests must be a non-negative integer")
    return data


def format_state(state):
    return json.dumps(state, indent=2, sort_keys=True) + "\n"


def compare_file_list(guard_name, baseline_list, current_list, replacement):
    base_set = set(baseline_list)
    cur_set = set(current_list)
    violations = [
        f"{guard_name}: {path}: new guarded file ({replacement})"
        for path in sorted(cur_set - base_set)
    ]
    notices = [
        f"stale baseline entry: {guard_name}: {path}"
        for path in sorted(base_set - cur_set)
    ]
    return violations, notices


def compare_count_map(guard_name, baseline_map, current_map, unit, zero_label, replacement):
    violations = []
    notices = []
    for path in sorted(set(baseline_map) | set(current_map)):
        base = baseline_map.get(path)
        cur = current_map.get(path)
        if base is None:
            violations.append(
                f"{guard_name}: {path}: {cur} {unit} (baseline {zero_label}; {replacement})"
            )
        elif cur is None:
            notices.append(
                f"stale baseline entry: {guard_name}: {path} (baseline {base}, now {zero_label})"
            )
        elif cur > base:
            violations.append(
                f"{guard_name}: {path}: {cur} {unit} exceeds baseline {base} ({replacement})"
            )
        elif cur < base:
            notices.append(
                f"stale baseline entry: {guard_name}: {path} (baseline {base}, now {cur})"
            )
    return violations, notices


def compare_state(baseline, current):
    violations = []
    notices = []

    v, n = compare_file_list(
        "claims_clauses_files",
        baseline["claims_clauses_files"],
        current["claims_clauses_files"],
        "delete redundant comments or move lasting rules into clarifying names or doc.go; see AGENTS.md Code Comments and daemon/README.md Testing conventions",
    )
    violations.extend(v)
    notices.extend(n)

    v, n = compare_file_list(
        "store_raw_mutation_tests",
        baseline["store_raw_mutation_tests"],
        current["store_raw_mutation_tests"],
        "test non-Tier-A store behavior through the store API without raw UPDATE/DELETE mutations, or, for a suite of a Tier A gate with no same-named production file, declare the file it covers in store_test_subjects; see daemon/README.md Testing conventions",
    )
    violations.extend(v)
    notices.extend(n)

    notices.extend(
        f"stale baseline entry: store_test_subjects: {path}"
        for path in sorted(
            set(baseline["store_test_subjects"]) - set(current["store_test_subjects"])
        )
    )

    v, n = compare_count_map(
        "store_row_inconsistent",
        baseline["store_row_inconsistent"],
        current["store_row_inconsistent"],
        "errRowInconsistent use(s)",
        "0",
        "decode non-Tier-A rows with plain validation; see daemon/README.md Testing conventions",
    )
    violations.extend(v)
    notices.extend(n)

    v, n = compare_count_map(
        "prompt_prose_tests",
        baseline["prompt_prose_tests"],
        current["prompt_prose_tests"],
        "strings.Contains( call(s)",
        "<3",
        "test prompt behavior rather than prose substrings; see daemon/README.md Testing conventions",
    )
    violations.extend(v)
    notices.extend(n)

    base_digests = baseline["screenshot_digests"]
    cur_digests = current["screenshot_digests"]
    if cur_digests > base_digests:
        violations.append(
            f"screenshot_digests: {DIGEST_DIR}/{DIGEST_GLOB}: {cur_digests} entries exceeds baseline {base_digests} (do not grow the screenshot digest matrix; see app/README.md Testing Conventions)"
        )
    elif cur_digests < base_digests:
        notices.append(
            f"stale baseline entry: screenshot_digests: baseline {base_digests}, now {cur_digests}"
        )

    return violations, notices


def load_baseline(path):
    return validate_baseline(json.loads(path.read_text(encoding="utf-8")))


def build_parser():
    parser = argparse.ArgumentParser(
        description=(
            "Enforce test-growth guards against a baseline; "
            "see daemon/README.md (Testing conventions, Test-growth guards)."
        )
    )
    parser.add_argument("--root", default=".")
    parser.add_argument("--baseline", default=None)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--update", action="store_true")
    mode.add_argument("--init", action="store_true")
    return parser


def main(argv):
    args = build_parser().parse_args(argv)
    root = Path(args.root)
    if not root.is_dir():
        print(f"check-test-guards: {root} is not a directory", file=sys.stderr)
        return 2
    baseline_path = (
        Path(args.baseline)
        if args.baseline is not None
        else root / "scripts" / "test-guards-baseline.json"
    )
    script_dir = Path(__file__).resolve().parent

    if args.init:
        if baseline_path.exists():
            print(
                f"check-test-guards: baseline already exists: {baseline_path}",
                file=sys.stderr,
            )
            return 2
        try:
            current = measure_state(root, script_dir, {})
            baseline_path.parent.mkdir(parents=True, exist_ok=True)
            baseline_path.write_text(format_state(current), encoding="utf-8")
        except (OSError, ValueError, RuntimeError) as err:
            print(f"check-test-guards: {err}", file=sys.stderr)
            return 2
        print(f"check-test-guards: wrote baseline {baseline_path}")
        return 0

    try:
        baseline = load_baseline(baseline_path)
        current = measure_state(root, script_dir, baseline["store_test_subjects"])
    except (OSError, ValueError, RuntimeError) as err:
        print(f"check-test-guards: {err}", file=sys.stderr)
        return 2

    violations, notices = compare_state(baseline, current)
    for notice in notices:
        print(f"check-test-guards: notice: {notice}")
    if violations:
        for violation in violations:
            print(f"check-test-guards: {violation}", file=sys.stderr)
        return 1

    if args.update:
        try:
            baseline_path.write_text(format_state(current), encoding="utf-8")
        except OSError as err:
            print(f"check-test-guards: {err}", file=sys.stderr)
            return 2
        print(f"check-test-guards: updated baseline {baseline_path}")
        return 0

    print(
        "check-test-guards: ok "
        f"(claims_clauses={len(current['claims_clauses_files'])}, "
        f"store_raw_mutations={len(current['store_raw_mutation_tests'])}, "
        f"store_row_inconsistent={len(current['store_row_inconsistent'])}/"
        f"{sum(current['store_row_inconsistent'].values())}, "
        f"prompt_prose={len(current['prompt_prose_tests'])}, "
        f"screenshot_digests={current['screenshot_digests']})"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
