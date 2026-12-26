#!/usr/bin/env python3
"""Discover, partition, and account for the daemon's default Go test families."""

import argparse
from collections import Counter
from datetime import datetime
import hashlib
import json
import math
import os
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent

# The daemon tests whose behaviour differs on macOS, the only ones a PR runs
# there; the full rest shard runs on macOS after the merge
# (devlog/2026-10-24-1255-macos-darwin-selection.md). A package is relative
# to the daemon module. `families` names top-level tests, or None takes the
# whole package, which suits only cheap packages. A listed package or family
# that no longer exists fails the shard: update the list, never drop the check.
# Every top-level test in a darwin-only test file joins the selection without
# a listing (darwin_only_families); any other darwin-sensitive test, such as
# one whose behaviour depends on the filesystem, is covered on PRs only once
# it is listed here.
DARWIN_SELECTION = [
    {"package": "internal/atomicfile", "families": None,
     "reason": "build tag: rename_noreplace_darwin.go"},
    {"package": "internal/operations", "families": None,
     "reason": "filesystem: setup resolves /var to /private"},
    {"package": "cmd/freeside-signet-dev", "families": None,
     "reason": "filesystem and network: case-folded store path, loopback-only listener"},
    {"package": "internal/export", "families": None,
     "reason": "build tag: *_unix_test.go"},
    {"package": "cmd/freesided", "families": [
        "TestPairingControlRejectsUnauthorizedPeers",
        "TestSetupCommandKeepsRegistrationCodeOutOfProcessArgumentsAndOutput",
        "TestUnderRootAcceptsAPFSFirmlinkAlias", "TestEnvironmentPaths",
        "TestAuthAddAdoptsTheStoreEnrollCodexEnrolled",
        "TestControlSocketAppliesTheReadinessGateToSubmissions"],
     "reason": "build tag (pairing_peer_darwin.go, setup_process_other_test.go), "
               "filesystem (APFS firmlinks, a TMPDIR under the /var link)"},
    {"package": "internal/daemonshell", "families": [
        "TestListenPrivileged", "TestListenPrivilegedAcceptsOnlyTailscaleOwnedAddresses",
        "TestConnectionModeOfBoundListener", "TestLoopbackTwinAddr", "TestListenLoopbackTwin"],
     "reason": "network: loopback and Tailscale binds"},
    {"package": "internal/publish", "families": [
        "TestNewKeystoreRejectsOverlap", "TestKeystoreWritesStayOutsideStateDir",
        "TestRejectMaterializationFilesystemCollisions",
        "TestMaterializationVerificationUsesRootedPaths"],
     "reason": "filesystem: case-insensitive APFS and rooted paths"},
    {"package": "internal/verify", "families": [
        "TestMaterializeRejectsCaseFoldingSymlinkCollision"],
     "reason": "filesystem: case-insensitive APFS"},
    {"package": "internal/importer", "families": [
        "TestDetectCollisions", "TestDetectCollisionsFileDirectory",
        "TestFoldedComponentsFullCaseFold", "TestDetectCollisionsFullFold",
        "TestDetectCollisionsIgnoresModifies", "TestDetectCollisionsDeterministicPartner",
        "TestImportCaseCollisionBlocksNothingButFlags",
        "TestCommitPlanPreboundsCaseFoldedDuplicateKeys",
        "TestManifestEntryCountCaseInsensitive"],
     "reason": "filesystem: case-insensitive APFS collision checks"},
    {"package": "internal/runnerio", "families": [
        "TestComposeClaudeInstructionsUsesRootedPaths"],
     "reason": "filesystem (runtime.GOOS path branches)"},
    {"package": "internal/exec/claude", "families": [
        "TestRuntimeDependencyCleanupDoesNotFollowReplacementSymlink"],
     "reason": "filesystem: the non-Linux mv branch"},
    {"package": "internal/cordon", "families": [
        "TestCreateTargetsProbeOnlyWhereTheAccountCouldWrite",
        "TestReadTargetsTakeTheHomesEntriesLiterally"],
     "reason": "uid: their mode cases hold only for an ordinary user, and Linux CI runs as root"},
]

DARWIN_PARALLEL = 16

REST_PACKAGE_ORDER = [
    "cmd/freesided",
    "internal/store",
    "internal/publish",
    "internal/engine",
    "internal/daemoncompose",
    "internal/signet",
    "internal/cordon",
    "internal/observe",
    "cmd/freeside-signet-dev",
]


OWN_PACKAGES = {"integration": ("/internal/integration",), "freesided": ("/cmd/freesided",),
                "store": ("/internal/store",), "engine": ("/internal/engine",),
                "publish": ("/internal/publish",), "daemoncompose": ("/internal/daemoncompose",),
                "signet-cordon": ("/internal/signet", "/internal/cordon")}
CARVED_FROM_REST = tuple(k for k in OWN_PACKAGES if k != "integration")
SPLITTABLE_KINDS = tuple(k for k, suffixes in OWN_PACKAGES.items() if len(suffixes) == 1)
GATE_KINDS = {"all": ("rest", *OWN_PACKAGES), "rest": ("rest", *CARVED_FROM_REST),
              "integration": ("integration",), "darwin": ("darwin",)}
BUILD_OUTPUT_ACTION = "build-output"
BUILD_FAIL_ACTION = "build-fail"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def list_packages(go, daemon):
    packages = subprocess.check_output([go, "list", "./..."], cwd=daemon, text=True).splitlines()
    require(packages and len(packages) == len(set(packages)), "empty or duplicate packages")
    require(all(re.fullmatch(r"[\w./-]+", p) for p in packages), "malformed package inventory")
    return packages


def discovery_events(events, packages):
    inventory = {p: [] for p in packages}
    completed = set()
    for event in events:
        require(isinstance(event, dict), "discovery event is not an object")
        require(event.get("Action") != BUILD_FAIL_ACTION, "compiled discovery failed")
        if event.get("Action") == BUILD_OUTPUT_ACTION:
            continue
        package = event.get("Package")
        require(package in inventory, "discovery returned an unknown package")
        require(event.get("Action") != "fail", "compiled discovery failed")
        if event.get("Action") in ("pass", "skip") and not event.get("Test"):
            require(package not in completed, "duplicate discovery completion")
            completed.add(package)
        for name in event.get("Output", "").splitlines():
            if name.startswith(("Test", "Example", "Fuzz")):
                require(name.isidentifier(), f"malformed discovered family: {name!r}")
                inventory[package].append(name)
    require(completed == set(packages), "incomplete compiled discovery")
    for names in inventory.values():
        require(len(names) == len(set(names)), "duplicate discovered family")
        names.sort()
    return inventory


def own_packages(packages, kind):
    owned = []
    for suffix in OWN_PACKAGES[kind]:
        matches = [p for p in packages if p.endswith(suffix)]
        require(len(matches) == 1, f"missing or ambiguous {kind} package: {suffix[1:]}")
        owned += matches
    return owned


def rest_packages(packages):
    excluded = {p for kind in OWN_PACKAGES for p in own_packages(packages, kind)}
    return [p for p in packages if p not in excluded]


def takes_inventory_from_run(kind, count):
    return kind == "rest" or kind in CARVED_FROM_REST and count == 1


def whole_shard_packages(packages, kind):
    return rest_packages(packages) if kind == "rest" else own_packages(packages, kind)


def discover(go, daemon, integration_only=False, *, packages=None, only=None):
    packages = list_packages(go, daemon) if packages is None else packages
    if integration_only:
        packages = own_packages(packages, "integration")
    if only is not None:
        require(set(only) <= set(packages), "discovery selection names an unknown package")
        packages = list(only)
    require(packages, "empty discovery selection")
    subset = integration_only or only is not None
    listing = subprocess.check_output(
        [go, "test", "-json", "-list", "."] + (packages if subset else ["./..."]),
        cwd=daemon, text=True
    )
    return discovery_events((json.loads(line) for line in listing.splitlines()), packages)


def run_inventory(events, packages):
    """Derive the families a run executed, in discovery_events()'s shape.

    Every top-level test, example with an output comment, and fuzz target
    emits exactly one `run` event whose name has no `/`, so these events list
    what `go test -list` lists without a second compile and link of every
    test binary (devlog/2026-11-07-1026-rest-shard-run-inventory.md). A
    package with no tests keeps an empty list; account() checks that every
    package completed.
    """
    inventory = {p: [] for p in packages}
    for event in events:
        require(isinstance(event, dict), "execution event is not an object")
        name = event.get("Test")
        if event.get("Action") != "run" or "/" in (name or ""):
            continue
        package = event.get("Package")
        require(package in inventory, "execution returned an unselected package")
        require(isinstance(name, str) and name.isidentifier()
                and name.startswith(("Test", "Example", "Fuzz")), f"malformed executed family: {name!r}")
        require(name not in inventory[package], f"duplicate executed family: {package}/{name}")
        inventory[package].append(name)
    for names in inventory.values():
        names.sort()
    return inventory


def filters_tests(goflags):
    return any(re.match(r"-{1,2}(test\.)?(run|skip|list)(=|$)", word) for word in goflags.split())


def darwin_packages(packages, daemon):
    """Map each DARWIN_SELECTION entry to its import path and families, then
    add every package's darwin-only families (darwin_only_families)."""
    selection = {}
    for entry in DARWIN_SELECTION:
        matches = [p for p in packages if p.endswith("/" + entry["package"])]
        require(len(matches) == 1, f"missing or ambiguous darwin package: {entry['package']}")
        # A repeated entry would silently replace the earlier one's families.
        require(matches[0] not in selection, f"duplicate darwin package: {entry['package']}")
        selection[matches[0]] = entry["families"]
    for package, families in darwin_only_families(packages, daemon).items():
        if package not in selection:
            selection[package] = families
        elif selection[package] is not None:
            selection[package] = sorted(set(selection[package]) | set(families))
    return selection


# GOOS values a file name can carry (go tool dist list). A known OS other
# than darwin or linux reads as off on both, so such a file is never
# darwin-only.
KNOWN_GOOS = {"aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js",
              "linux", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos"}
# Build tags each platform's CI satisfies beyond its GOOS. An architecture
# or go1.N tag reads as on everywhere, and any other tag, such as an opt-in
# suite's, as off, since CI doesn't set it.
PLATFORM_TAGS = {"darwin": {"darwin", "unix", "cgo", "gc"}, "linux": {"linux", "unix", "cgo", "gc"}}
KNOWN_GOARCH = {"386", "amd64", "arm", "arm64", "loong64", "mips", "mips64", "mips64le", "mipsle",
                "ppc64", "ppc64le", "riscv64", "s390x", "wasm"}
# A top-level test, by Go's rule: Test followed by nothing or a non-lowercase
# character, taking only *testing.T, so TestMain is never one.
TEST_FUNC = re.compile(r"^func (Test(?![a-z])\w*)\(\s*\w+\s+\*testing\.T\s*\)", re.M)


def builds_on(file, platform):
    """Whether a test file is compiled into the package's tests on platform,
    by its name's OS suffix and its //go:build line."""
    parts = file.name[:-len("_test.go")].split("_")[1:]
    if parts and parts[-1] in KNOWN_GOARCH:
        parts = parts[:-1]
    if parts and parts[-1] in KNOWN_GOOS and parts[-1] != platform:
        return False
    for line in file.read_text().splitlines():
        if line.startswith("package "):
            break
        if line.startswith("//go:build "):
            expression = line[len("//go:build "):]
            tokens = re.findall(r"&&|\|\||!|\(|\)|[\w.]+|\S", expression)
            words = {"&&": "and", "||": "or", "!": "not", "(": "(", ")": ")"}
            python = []
            for token in tokens:
                if token in words:
                    python.append(words[token])
                else:
                    require(re.fullmatch(r"[\w.]+", token), f"malformed build constraint in {file}")
                    on = (token in PLATFORM_TAGS[platform] or token in KNOWN_GOARCH
                          or token.startswith("go1."))
                    python.append(str(on))
            # Only True, False, and, or, not, and parentheses reach eval.
            return bool(eval(" ".join(python), {"__builtins__": {}}))
    return True


def darwin_only_families(packages, daemon):
    """The top-level tests in each package's test files that build on darwin
    and not on linux: Linux CI never runs them, so only the macOS job can."""
    module = (Path(daemon) / "go.mod").read_text().splitlines()[0].removeprefix("module ").strip()
    selected = {}
    for package in packages:
        if package != module and not package.startswith(module + "/"):
            continue
        directory = Path(daemon) / package[len(module):].lstrip("/")
        names = set()
        for file in sorted(directory.glob("*_test.go")):
            if builds_on(file, "darwin") and not builds_on(file, "linux"):
                names.update(TEST_FUNC.findall(file.read_text()))
        if names:
            selected[package] = sorted(names)
    return selected


def rest_order(packages):
    """Return packages with REST_PACKAGE_ORDER's matches first, in hint order,
    then every other package in its original order."""
    hinted = [p for entry in REST_PACKAGE_ORDER for p in packages if p.endswith("/" + entry)]
    ordered = hinted + [p for p in packages if p not in hinted]
    require(Counter(ordered) == Counter(packages), "rest order must keep each package once")
    return ordered


def darwin_families(selection, inventory):
    selected = {}
    for package, families in selection.items():
        if families is None:
            selected[package] = inventory[package]
            continue
        missing = sorted(set(families) - set(inventory[package]))
        require(not missing, f"darwin families not discovered in {package}: {', '.join(missing)}")
        selected[package] = sorted(families)
    return selected


def run_pattern(names):
    return "^(" + "|".join(re.escape(n) for n in names) + ")$"


def partition(names, count, weights):
    require(type(count) is int and count > 0, "shard count must be positive")
    require(names and len(names) == len(set(names)), "empty or duplicate families")
    require(isinstance(weights, dict), "weights must be an object")
    require(all(isinstance(k, str) and type(v) in (int, float) and math.isfinite(v) and v > 0
                for k, v in weights.items()), "weights must be finite positive seconds")
    bins = [[] for _ in range(count)]
    totals = [0.0] * count
    # Removed entries are harmless hints; new families get a unit weight.
    for name in sorted(names, key=lambda n: (-weights.get(n, 1), n)):
        index = min(range(count), key=lambda i: (totals[i], i))
        bins[index].append(name)
        totals[index] += weights.get(name, 1)
    validate_partition(names, bins)
    return [sorted(b) for b in bins]


def kind_weights(path, kind):
    value = read_json(path)
    require(isinstance(value, dict) and all(isinstance(v, dict) for v in value.values()),
            "the weight file must map each shard kind to its weights")
    return value.get(kind, {})


def validate_partition(names, bins):
    require(all(bins), "empty shard selection")
    require(Counter(n for b in bins for n in b) == Counter(names),
            "shards must cover each discovered family exactly once")


def account(events, inventory):
    runs = Counter()
    cases = {}
    packages = {}
    for event in events:
        require(isinstance(event, dict), "execution event is not an object")
        require(event.get("Action") != BUILD_FAIL_ACTION, "test build failed")
        if event.get("Action") == BUILD_OUTPUT_ACTION:
            continue
        package = event.get("Package")
        require(package in inventory, "execution returned an unselected package")
        name = event.get("Test")
        action = event.get("Action")
        require(action in ("start", "run", "pause", "cont", "output", "pass", "skip", "fail"),
                "unknown execution action")
        seconds = event.get("Elapsed", 0)
        require(type(seconds) in (int, float) and math.isfinite(seconds) and seconds >= 0,
                "invalid elapsed time")
        if name:
            require(name.split("/", 1)[0] in inventory[package],
                    f"execution returned an unselected family: {name}")
            key = (package, name)
            if action == "run":
                runs[key] += 1
            if action in ("pass", "skip", "fail"):
                require(key not in cases, "duplicate test outcome")
                require(action != "fail", f"test failed: {package}/{name}")
                cases[key] = {"package": package, "name": name, "outcome": action,
                              "seconds": event.get("Elapsed", 0)}
        elif action in ("pass", "skip", "fail"):
            require(package not in packages and action != "fail", "failed or duplicate package outcome")
            packages[package] = {"outcome": action, "seconds": event.get("Elapsed", 0)}
    require(set(packages) == set(inventory), "missing package completion")
    expected = {(p, n) for p, names in inventory.items() for n in names}
    require(expected <= set(cases), "missing discovered family outcome")
    require(set(runs) == set(cases) and all(n == 1 for n in runs.values()),
            "missing, duplicate, or incomplete test execution")
    return {"packages": packages, "cases": [cases[k] for k in sorted(cases)]}


def write_json(directory, name, value):
    if directory:
        (directory / name).write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def run(args):
    require(args.count > 0 and 1 <= args.index <= args.count, "invalid shard index/count")
    require(args.integration_count is None or args.integration_count > 0,
            "integration shard count must be positive")
    require(args.kind in SPLITTABLE_KINDS or args.count == 1,
            f"{args.kind} shard requires index=1 and count=1")
    require(args.kind != "integration" or args.integration_count in (None, args.count),
            "conflicting integration shard counts")
    directory = args.evidence_dir
    if directory:
        directory.mkdir(parents=True, exist_ok=True)
        # A report only becomes evidence after this invocation accounts for
        # every family, and a run-derived inventory only after its run succeeds.
        for name in ("execution.json", "inventory.json"):
            (directory / name).unlink(missing_ok=True)
    packages = list_packages(args.go, args.daemon)
    write_json(directory, "packages.json", packages)
    split = []
    base = [args.go, "test", "-json", "-count=1"]
    if args.kind == "darwin":
        base.append(f"-parallel={DARWIN_PARALLEL}")
    from_run = takes_inventory_from_run(args.kind, args.count)
    if from_run:
        targets = whole_shard_packages(packages, args.kind)
        require(targets, "empty package selection")
        require(not filters_tests(os.environ.get("GOFLAGS", "")), f"GOFLAGS filters the {args.kind} shard's tests")
        commands = [base + rest_order(targets)]
    else:
        if args.kind == "darwin":
            darwin = darwin_packages(packages, args.daemon)
            targets = list(darwin)
            inventory = discover(args.go, args.daemon, packages=packages, only=targets)
            selected = darwin_families(darwin, inventory)
            # One -run applies to every package in a command, and accounting
            # rejects an unselected family, so each filtered package runs alone.
            whole = [p for p, families in darwin.items() if families is None]
            commands = ([base + whole] if whole else []) + [
                base + ["-run", run_pattern(selected[p]), p]
                for p, families in darwin.items() if families is not None]
        else:
            targets = own_packages(packages, args.kind)
            package, = targets
            inventory = discover(args.go, args.daemon, packages=packages, only=targets)
            split = partition(inventory[package], args.count, kind_weights(args.weights, args.kind))
            selected = {package: split[args.index - 1]}
            commands = [base + ["-run", run_pattern(selected[package]), package]]
        require(selected, "empty package selection")
        write_json(directory, "inventory.json", inventory)
    write_json(directory, "partition.json", {"kind": args.kind, "count": args.count, "split": split})
    print(f"shard {args.kind} {args.index}/{args.count}: {len(targets)} packages", file=sys.stderr)
    evidence = (directory / "tests.jsonl").open("w") if directory else None
    events = []
    invalid = None
    code = 0
    try:
        for command in commands:
            with subprocess.Popen(command, cwd=args.daemon, stdout=subprocess.PIPE, text=True) as child:
                for line in child.stdout:
                    sys.stdout.write(line)
                    if evidence:
                        evidence.write(line)
                    try:
                        events.append(json.loads(line))
                    except ValueError as error:
                        invalid = error
                code = child.wait()
            if code:
                break
    finally:
        if evidence:
            evidence.close()
    if code:
        return code if code > 0 else 128 - code
    require(invalid is None, "malformed JSON execution output")
    if from_run:
        inventory = selected = run_inventory(events, targets)
    report = account(events, selected)
    if from_run:
        write_json(directory, "inventory.json", inventory)
    report.update({"kind": args.kind, "index": args.index, "count": args.count,
                   "commands": commands, "inventory": selected})
    report["goflags"] = os.environ.get("GOFLAGS", "")
    write_json(directory, "execution.json", report)
    print(f"accounted for {len(report['cases'])} default test cases", file=sys.stderr)
    return 0


CHECKOUT_READERS = {
    "TestDriftReplay",
    "TestProductionExportReportsUsageOnlyAfterItsWriteCommits",
    "TestPublicationAuthorStoresTextAndPolicyApprovedClose",
}


def cordoned_partitions(families, count, weights):
    readers = sorted(CHECKOUT_READERS.intersection(families))
    if count < 3 or not readers or len(families) - len(readers) < count - 1:
        return partition(families, count, weights)
    rest = [name for name in families if name not in CHECKOUT_READERS]
    bins = partition(rest, count - 1, weights) + [readers]
    validate_partition(families, bins)
    return bins


def local(args):
    """Print the go test invocations of a full local check.sh run.

    One `rest <package>` line per package outside internal/integration, then
    one `integration <package> <pattern>` line per partition, in bin order.
    The format is private to scripts/check.sh: fields hold no whitespace,
    since list_packages and discovery_events reject it. Every line is built
    before any is printed, so a failure prints nothing to stdout.
    """
    require(args.count > 0, "partition count must be positive")
    packages = list_packages(args.go, args.daemon)
    try:
        inventory = discover(args.go, args.daemon, True, packages=packages)
    except subprocess.CalledProcessError as error:
        # -json wraps the compiler's report in events; unwrap it so a
        # build failure reads as it would from a plain go test.
        for line in (error.output or "").splitlines():
            try:
                event = json.loads(line)
            except ValueError:
                event = {"Output": line + "\n"}
            if isinstance(event, dict):
                sys.stderr.write(str(event.get("Output", "")))
        raise
    (package, families), = inventory.items()
    # Before partition() builds the bins, so a mistyped huge count can't
    # allocate them.
    require(args.count <= len(families),
            f"{args.count} partitions exceed {len(families)} integration families")
    split = cordoned_partitions if args.cordoned else partition
    bins = split(families, args.count, kind_weights(args.weights, "integration"))
    rest = [p for p in packages if p != package]
    lines = [f"rest {p}" for p in (rest_order(rest) if args.cordoned else rest)]
    lines += [f"integration {package} {run_pattern(b)}" for b in bins]
    print("\n".join(lines))
    return 0


def read_json(path):
    return json.loads(path.read_text())


def read_events(path):
    return [json.loads(line) for line in path.read_text().splitlines()]


def run_attempt(identity):
    value = identity.get("GITHUB_RUN_ATTEMPT")
    if value == "":
        return 0  # Local evidence has no CI attempt.
    require(isinstance(value, str) and re.fullmatch(r"[1-9][0-9]*", value), "invalid run attempt")
    return int(value)


def latest_attempts(paths):
    # A failed-jobs rerun reruns only the failed shards, so the shards that
    # passed keep their evidence in an earlier attempt. Each shard counts its
    # latest attempt: the aggregator's gate already required every shard job
    # to succeed, and a successful job uploads its own attempt's evidence.
    candidates = {}
    for path in paths:
        report = read_json(path)
        attempt = run_attempt(read_json(path.parent / "metadata.json"))
        candidates.setdefault((report["kind"], report["index"], report["count"]), []).append(
            (attempt, path, report))
    kept = []
    for shard in candidates.values():
        attempts = [attempt for attempt, _, _ in shard]
        require(len(set(attempts)) == len(attempts), "duplicate shard evidence in one attempt")
        kept.append(max(shard, key=lambda candidate: candidate[0]))
    if os.environ.get("GITHUB_RUN_ATTEMPT"):
        current = int(os.environ["GITHUB_RUN_ATTEMPT"])
        require(all(attempt <= current for attempt, _, _ in kept), "evidence belongs to a later attempt")
    return [path for _, path, _ in kept], [report for _, _, report in kept]


def require_shard_set(reports, kinds):
    declared = {}
    for report in reports:
        declared.setdefault(report["kind"], []).append((report["index"], report["count"]))
    require(set(declared) == set(kinds), "missing or unexpected shard kind: "
            + ", ".join(sorted(set(declared) ^ set(kinds))))
    for kind, positions in declared.items():
        count = positions[0][1]
        require(type(count) is int and count > 0 and (count == 1 or kind in SPLITTABLE_KINDS),
                f"invalid {kind} shard count")
        require(all(other == count for _, other in positions), f"{kind} shards disagree about their count")
        require(Counter(index for index, _ in positions) == Counter(range(1, count + 1)),
                f"missing, duplicate, or unexpected {kind} shard")


def verify_reports(paths, shards="all", daemon=ROOT / "daemon"):
    require(shards in GATE_KINDS, "invalid shard selection")
    require(paths, "missing shard reports")
    paths, reports = latest_attempts(paths)
    require_shard_set(reports, GATE_KINDS[shards])
    packages = read_json(paths[0].parent / "packages.json")
    require(isinstance(packages, list) and packages and len(set(packages)) == len(packages),
            "invalid package inventory")
    for kind in OWN_PACKAGES:
        own_packages(packages, kind)
    identity = read_json(paths[0].parent / "metadata.json")
    require(isinstance(identity, dict) and all(identity.get(k) for k in
            ("tested_commit", "production_tree", "go", "platform")), "missing tested identity")
    if os.environ.get("GITHUB_RUN_ID"):
        require(identity.get("GITHUB_RUN_ID") == os.environ["GITHUB_RUN_ID"], "evidence belongs to another run")
    if os.environ.get("GITHUB_SHA"):
        require(identity["tested_commit"] == os.environ["GITHUB_SHA"], "evidence tested another commit")
    inventory, cases, splits = {}, {}, {}
    for path, report in zip(paths, reports):
        directory = path.parent
        other = read_json(directory / "metadata.json")
        require(all(other.get(k) == identity.get(k) for k in
                    ("tested_commit", "production_tree", "go", "platform", "PR_HEAD", "PR_BASE",
                     "GITHUB_RUN_ID", "ImageOS")),
                "evidence identities differ")
        require(read_json(directory / "packages.json") == packages, "inconsistent package inventory")
        discovered = read_json(directory / "inventory.json")
        selected = report["inventory"]
        kind, count = report["kind"], report["count"]
        if takes_inventory_from_run(kind, count):
            whole = whole_shard_packages(packages, kind)
            require(set(discovered) == set(whole) and selected == discovered,
                    f"{kind} shard omitted a package or family")
            require(not filters_tests(report["goflags"]), f"GOFLAGS filtered the {kind} shard's tests")
            require(discovered == run_inventory(read_events(directory / "tests.jsonl"), whole),
                    f"{kind} inventory differs from raw events")
        elif kind == "darwin":
            darwin = darwin_packages(packages, daemon)
            require(set(discovered) == set(darwin) and selected == darwin_families(darwin, discovered),
                    "darwin shard omitted a package or family")
        else:
            package, = own_packages(packages, kind)
            require(set(discovered) == {package}, f"invalid {kind} inventory")
            assignment = read_json(directory / "partition.json")
            split = assignment["split"]
            require((assignment["kind"], assignment["count"], len(split)) == (kind, count, count),
                    f"invalid {kind} partition")
            validate_partition(discovered[package], split)
            require(selected == {package: split[report["index"] - 1]}, "stale or incorrect assignment")
            require(splits.setdefault(kind, split) == split, f"inconsistent {kind} shard partitions")
        for p, names in discovered.items():
            require(p not in inventory or inventory[p] == names, "inconsistent compiled discovery")
            inventory[p] = names
        # Re-account raw events instead of trusting a saved success or case list.
        actual = account(read_events(directory / "tests.jsonl"), selected)
        require(actual["cases"] == report["cases"] and actual["packages"] == report["packages"],
                "execution report differs from raw events")
        for case in actual["cases"]:
            key = (case["package"], case["name"])
            require(key not in cases, "duplicate shard case")
            cases[key] = case["outcome"]
    integration = set(own_packages(packages, "integration"))
    covered = {"all": set(packages), "rest": set(packages) - integration, "integration": integration,
               "darwin": set(darwin_packages(packages, daemon)) if shards == "darwin" else set()}[shards]
    require(set(inventory) == covered, "missing package discovery")
    print(f"PASS: accounted for {len(cases)} cases in {len(packages)} packages")
    return inventory, cases, identity


def compare(args):
    inventory, observed, identity = verify_reports(args.reports)
    # The independent compiled baseline inventory catches omissions shared by
    # the candidate's discovery and execution, including a whole package.
    baseline_packages = (args.baseline.parent / "packages.txt").read_text().splitlines()
    require(baseline_packages and len(set(baseline_packages)) == len(baseline_packages),
            "invalid baseline package inventory")
    expected_inventory = discovery_events(
        read_events(args.baseline.parent / "discovery.jsonl"), baseline_packages)
    baseline_identity = read_json(args.baseline.parent / "metadata.json")
    require(all(identity.get(k) and identity[k] == baseline_identity.get(k) for k in
                ("production_tree", "go", "platform", "ImageOS")),
            "baseline production, toolchain, or runner family differs")
    require(expected_inventory == inventory, "compiled inventories differ from baseline")
    baseline = account(read_events(args.baseline), expected_inventory)
    expected = {(c["package"], c["name"]): c["outcome"] for c in baseline["cases"]}
    require(expected == observed, "shard cases/outcomes differ from successful baseline")
    print(f"PASS: preserved all {len(expected)} cases and {len(inventory)} packages")


def metadata(args):
    def output(*command):
        directory = ROOT / "daemon" if command[0] == "go" else ROOT
        return subprocess.check_output(command, cwd=directory, text=True).strip()
    tree = output("git", "ls-tree", "-r", "HEAD", "daemon")
    tree = "\n".join(line for line in tree.splitlines() if not line.endswith("\tdaemon/README.md"))
    value = {"tested_commit": output("git", "rev-parse", "HEAD"),
             "production_tree": hashlib.sha256(tree.encode()).hexdigest(),
             "go": output("go", "version"), "git": output("git", "--version"),
             "platform": output("go", "env", "GOOS", "GOARCH").splitlines()}
    for key in ("GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "PR_HEAD", "PR_BASE", "ImageOS",
                "ImageVersion", "CACHE_HIT", "CACHE_KEY"):
        value[key] = os.environ.get(key, "")
    args.evidence_dir.mkdir(parents=True, exist_ok=True)
    write_json(args.evidence_dir, "metadata.json", value)


def event_time(text):
    match = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)", text)
    require(match, f"malformed event time: {text!r}")
    stamp, fraction, zone = match.groups()
    zone = "+00:00" if zone == "Z" else zone
    return datetime.fromisoformat(f"{stamp}.{(fraction or '')[:6].ljust(6, '0')}{zone}").timestamp()


def family_costs(elapsed):
    children = {}
    for name in elapsed:
        ancestor = name.rpartition("/")[0]
        while ancestor and ancestor not in elapsed:
            ancestor = ancestor.rpartition("/")[0]
        if ancestor:
            children.setdefault(ancestor, []).append(name)
    def cost(name):
        return max(elapsed[name], sum(cost(child) for child in children.get(name, [])))
    return {name: cost(name) for name in elapsed if "/" not in name}


def weights(paths, current):
    value = {}
    for path in paths:
        elapsed, times = {}, {}
        for event in read_events(path):
            require(isinstance(event, dict), "execution event is not an object")
            package, name, seconds = event.get("Package"), event.get("Test"), event.get("Elapsed")
            kind = next((k for k in SPLITTABLE_KINDS
                         if isinstance(package, str) and package.endswith(OWN_PACKAGES[k])), None)
            if kind is None:
                continue
            if isinstance(event.get("Time"), str):
                times.setdefault(kind, []).append(event_time(event["Time"]))
            if (isinstance(name, str) and event.get("Action") in ("pass", "fail", "skip")
                    and type(seconds) in (int, float) and math.isfinite(seconds) and seconds >= 0):
                recorded = elapsed.setdefault(kind, {})
                require(name not in recorded, f"duplicate test outcome: {name}")
                recorded[name] = seconds
        for kind, recorded in elapsed.items():
            costs = family_costs(recorded)
            require(times.get(kind), f"{kind} events carry no times: {path}")
            total = sum(costs.values())
            scale = (max(times[kind]) - min(times[kind])) / total if total else 0
            families = value.setdefault(kind, {})
            for name, seconds in costs.items():
                require(name not in families, f"duplicate {kind} family: {name}")
                families[name] = max(round(seconds * scale, 2), 0.01)
    missing = sorted(set(read_json(current)) - set(value))
    require(not missing, f"no test events for a weighted kind: {', '.join(missing)}")
    require(value, "no splittable shard's families in the test events")
    return value


def gate(needs, expected, skipped=()):
    # A child that runs only on the other event (the macOS push job on a PR)
    # must be present and skipped, never absent, failed, or quietly run.
    require(set(needs) == set(expected) | set(skipped) and not set(expected) & set(skipped),
            "missing or unexpected required child job")
    require(all(isinstance(value, dict) for value in needs.values()), "malformed child job result")
    require(all(needs[name].get("result") == "success" for name in expected),
            "every required child job must succeed")
    require(all(needs[name].get("result") == "skipped" for name in skipped),
            "every other-event child job must be skipped")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    shard = commands.add_parser("run")
    shard.add_argument("--kind", choices=("rest", *OWN_PACKAGES, "darwin"), required=True)
    shard.add_argument("--index", type=int, required=True, help="one-based shard index")
    shard.add_argument("--count", type=int, required=True)
    shard.add_argument("--integration-count", type=int)
    shard.add_argument("--go", default="go")
    shard.add_argument("--daemon", type=Path, default=ROOT / "daemon")
    shard.add_argument("--weights", type=Path, default=ROOT / "scripts/daemon-test-shards.json")
    shard.add_argument("--evidence-dir", type=Path)
    partitions = commands.add_parser("local", help="print a full local run's go test invocations")
    partitions.add_argument("--count", type=int, required=True, help="integration partitions")
    partitions.add_argument("--cordoned", action="store_true")
    partitions.add_argument("--go", default="go")
    partitions.add_argument("--daemon", type=Path, default=ROOT / "daemon")
    partitions.add_argument("--weights", type=Path, default=ROOT / "scripts/daemon-test-shards.json")
    comparison = commands.add_parser("compare")
    comparison.add_argument("--baseline", type=Path, required=True)
    comparison.add_argument("reports", type=Path, nargs="+")
    verification = commands.add_parser("verify")
    verification.add_argument("--shards", choices=tuple(GATE_KINDS), default="all",
                              help="the shard set the workflow declares for this gate")
    verification.add_argument("--daemon", type=Path, default=ROOT / "daemon",
                              help="the module whose darwin-only test files the darwin set adds")
    verification.add_argument("reports", type=Path, nargs="+")
    weighting = commands.add_parser("weights", help="print every split kind's family weights from test events")
    weighting.add_argument("events", type=Path, nargs="+", help="split shards' tests.jsonl files")
    weighting.add_argument("--weights", type=Path, default=ROOT / "scripts/daemon-test-shards.json",
                           help="the current weight file, whose kinds must all have events")
    identity = commands.add_parser("metadata")
    identity.add_argument("--evidence-dir", type=Path, required=True)
    final = commands.add_parser("gate")
    final.add_argument("--needs", required=True)
    final.add_argument("--expected", nargs="+", required=True)
    final.add_argument("--skipped", nargs="*", default=[], help="children that must have been skipped")
    args = parser.parse_args()
    try:
        if args.command == "run":
            return run(args)
        if args.command == "local":
            return local(args)
        if args.command == "compare":
            compare(args)
        elif args.command == "verify":
            verify_reports(args.reports, args.shards, args.daemon)
        elif args.command == "weights":
            print(json.dumps(weights(args.events, args.weights), indent=2, sort_keys=True))
        elif args.command == "metadata":
            metadata(args)
        else:
            gate(json.loads(args.needs), args.expected, args.skipped)
    except (ValueError, KeyError, TypeError, OSError, subprocess.CalledProcessError) as error:
        print(f"daemon-test-shards: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
