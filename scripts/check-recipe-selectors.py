#!/usr/bin/env python3
"""Check that the verification recipe's path rules match CI's selectors.

Freeside's recipe (.freeside/verify.json) skips a command when no changed
path matches its "paths" (daemon/README.md, A command can name the paths
that make it run). Each command's paths copy the select_component call in
.github/workflows/pull-request.yml that runs the same check, so a change CI
would check is a change verification checks. This script fails when the two
disagree.

The same workflow maps some scripts paths to the suites that cover them, one
select_suites call per entry, and a pull request that changes only mapped
paths runs only those suites. This script also fails when that map no longer
matches the tree.

Usage: check-recipe-selectors.py [--recipe <file>] [--workflow <file>] [--root <dir>]
Defaults are the repository's own files, read from the working directory;
--root is the tree the suite map is checked against.

Rules:
- A command maps to a selector by its `scripts/check.sh <component> [step...]`
  tokens. daemon, app, api, docs, and convergence map to the selector of the
  same name. scripts maps by step: vocabulary to the vocabulary selector;
  tier-a-paths, credential-literals, recipe-selectors, and test-guards, which
  CI runs on every pull request, to no selector; any other step to the scripts
  selector. A scripts command with no steps, or with steps that map to more
  than one of these, is refused.
- A selector entry is a directory prefix ending in /, an exact file, or an
  exclusion `!<exact README.md path>` that drops that one file from CI's
  selection. An exclusion that names a directory, a glob, or any file whose
  basename isn't README.md is refused.
- A command mapped to a selector carries "paths" equal, as a set, to that
  selector's entries without its exclusions or `.github/workflows/` entries.
  The daemon's recipe format refuses globs and has no exclusion, so
  verification still runs on a README-only change, and `run_all_on` already
  requires `.github/workflows/`: broader than CI, which is the safe direction.
- A command mapped to no selector, or that names no check.sh component at
  all, carries no "paths": it always runs.
- "run_all_on" holds .github/workflows/ and scripts/check.sh.
- Every key is spelled exactly as the daemon's recipe format names it. The
  daemon matches keys ignoring case, so a "Paths" this script didn't read
  would still skip its command.

Suite map rules:
- Every suite an entry lists is a scripts/test-*.sh file. Every path, an
  exclusion's included, exists (a directory when it ends in /, else a file)
  and falls inside the scripts selector. An exclusion names one file, of any
  basename.
- A suite that names an entry's path is in that entry. A file counts as named
  by its basename, a directory by its path without the trailing slash, each
  matched as a whole word. A suite naming itself doesn't count. This can't see
  a path a suite builds from parts, which only a full run catches.
- No other file under scripts/, app/scripts/, or .githooks/ names a mapped
  script, because a change to the script could then break something its suites
  don't cover. Mapped suites are exempt, because check.sh lists suite names in
  its timing table. Directories are too, so this can't see a suite that reads
  a mapped directory only by running another script.

Exit codes: 0 when they agree, 1 on a disagreement, 2 on a usage error or a
file it can't read.
"""

import argparse
import json
import re
import shlex
import sys
from pathlib import Path

COMPONENT_SELECTORS = {
    "daemon": "daemon",
    "app": "app",
    "api": "api",
    "docs": "docs",
    "convergence": "convergence",
}
ALWAYS_RUN_SCRIPTS_STEPS = {"tier-a-paths", "credential-literals", "recipe-selectors", "test-guards"}
REQUIRED_RUN_ALL_ON = (".github/workflows/", "scripts/check.sh")
WORKFLOW_PREFIX = ".github/workflows/"
EXCLUSION_PREFIX = "!"
EXCLUDABLE_BASENAME = "README.md"
GLOB_CHARACTERS = set("*?[]{}")
RECIPE_KEYS = {"commands", "capture", "run_all_on"}
COMMAND_KEYS = {"argv", "room", "history", "paths"}
SUITE_GLOB = "scripts/test-*.sh"
SCRIPT_DIRECTORIES = ("scripts", "app/scripts", ".githooks")


def shell_calls(workflow_text, function):
    joined_continuations = re.sub(r"\\\n", " ", workflow_text)
    return [
        shlex.split(line, comments=True)[1:]
        for line in joined_continuations.splitlines()
        if line.lstrip().startswith(function + " ")
    ]


def selectors(workflow_text):
    """Return {name: [entries]} from the select_component calls."""
    found = {}
    for words in shell_calls(workflow_text, "select_component"):
        if words:
            if words[0] in found:
                raise ValueError(f"selector {words[0]} is defined twice")
            found[words[0]] = words[1:]
    return found


def suite_map(workflow_text):
    entries = []
    for words in shell_calls(workflow_text, "select_suites"):
        if len(words) < 2 or not words[0].split():
            raise ValueError(f"select_suites {words} lacks suites or paths")
        entries.append((words[0].split(), words[1:]))
    return entries


def selector_for(argv):
    """Return (selector name or None, refusal or None) for one command."""
    if "scripts/check.sh" not in argv:
        return None, None
    rest = argv[argv.index("scripts/check.sh") + 1 :]
    if not rest:
        return None, "names scripts/check.sh with no component"
    component, steps = rest[0], rest[1:]
    if component in COMPONENT_SELECTORS:
        return COMPONENT_SELECTORS[component], None
    if component != "scripts":
        return None, f"names unknown check.sh component {component!r}"
    if not steps:
        return None, "runs every scripts step, which CI runs on different triggers"
    kinds = set()
    for step in steps:
        if step in ALWAYS_RUN_SCRIPTS_STEPS:
            kinds.add(None)
        elif step == "vocabulary":
            kinds.add("vocabulary")
        else:
            kinds.add("scripts")
    if len(kinds) > 1:
        return None, "mixes scripts steps CI runs on different triggers"
    return kinds.pop(), None


def is_exclusion(entry):
    return entry.startswith(EXCLUSION_PREFIX)


def is_workflow_entry(entry):
    return entry.startswith(WORKFLOW_PREFIX)


def included(entries):
    return {entry for entry in entries if not is_exclusion(entry) and not is_workflow_entry(entry)}


def exclusion_problems(found):
    problems = []
    for name, entries in found.items():
        for entry in entries:
            if not is_exclusion(entry):
                continue
            path = entry[len(EXCLUSION_PREFIX) :]
            exact_readme = (
                not path.startswith("/")
                and path.rsplit("/", 1)[-1] == EXCLUDABLE_BASENAME
                and not GLOB_CHARACTERS & set(path)
            )
            if not exact_readme:
                problems.append(f"selector {name!r} excludes {path!r}, which is not an exact {EXCLUDABLE_BASENAME} path")
    return problems


def workflow_entry_problems(found):
    problems = []
    for name, entries in found.items():
        for entry in entries:
            if not is_workflow_entry(entry):
                continue
            if GLOB_CHARACTERS & set(entry):
                problems.append(f"selector {name!r} workflow entry {entry!r} contains glob characters")
    return problems


def selects(entries, path):
    return f"{EXCLUSION_PREFIX}{path}" not in entries and any(
        path.startswith(entry) if entry.endswith("/") else path == entry for entry in entries if not is_exclusion(entry)
    )


def names(text, path):
    word = path.rstrip("/") if path.endswith("/") else path.rsplit("/", 1)[-1]
    return re.search(rf"(?<![\w-]){re.escape(word)}(?![\w-])", text) is not None


def read_script_tree(root):
    return {
        file.relative_to(root).as_posix(): file.read_text(encoding="utf-8", errors="replace")
        for directory in SCRIPT_DIRECTORIES
        for file in sorted((root / directory).rglob("*"))
        if file.is_file() and "__pycache__" not in file.parts
    }


def suite_map_problems(entries, scripts_selector, root):
    if not entries:
        return []
    problems = []
    texts = read_script_tree(root)
    suites = {file.relative_to(root).as_posix() for file in root.glob(SUITE_GLOB)}
    for listed, patterns in entries:
        label = f"select_suites entry for {patterns[0]}"
        covered = {f"scripts/{name}" for name in listed}
        for suite in sorted(covered - suites):
            problems.append(f"{label} lists {suite}, which is not a suite; remove or rename it in the entry")
        for pattern in patterns:
            path = pattern.removeprefix(EXCLUSION_PREFIX)
            wants_directory = pattern.endswith("/") and not is_exclusion(pattern)
            exists = (root / path).is_dir() if wants_directory else (root / path).is_file()
            if not exists:
                kind = "directory" if wants_directory else "file"
                problems.append(f"{label} names {pattern}, which is not an existing {kind}; remove or rename it")
            if not selects(scripts_selector, path):
                problems.append(f"{label} names {pattern}, which the scripts selector does not select; remove it")
        for path in patterns:
            if is_exclusion(path):
                continue
            for suite in sorted(suites - covered - {path}):
                if names(texts[suite], path):
                    problems.append(f"{label} lacks {suite}, which names {path}; add the suite to the entry")
            if path.endswith("/") or path in suites:
                continue
            for file in sorted(set(texts) - suites - {path}):
                if names(texts[file], path):
                    problems.append(f"{label} maps {path}, which {file} names; remove the entry so CI runs every suite")
    return problems


def command_argv(command):
    return command if isinstance(command, list) else command.get("argv", [])


def disagreements(recipe, found):
    problems = [f"recipe carries key {key!r}" for key in sorted(set(recipe) - RECIPE_KEYS)]
    problems.extend(exclusion_problems(found))
    problems.extend(workflow_entry_problems(found))
    for index, command in enumerate(recipe.get("commands", [])):
        argv = command_argv(command)
        label = f"command {index} ({' '.join(argv)})"
        if isinstance(command, dict):
            problems.extend(f"{label} carries key {key!r}" for key in sorted(set(command) - COMMAND_KEYS))
        paths = None if isinstance(command, list) else command.get("paths")
        name, refusal = selector_for(argv)
        if refusal:
            problems.append(f"{label} {refusal}")
            continue
        if name is None:
            if paths is not None:
                problems.append(f"{label} maps to no CI selector, so it must carry no paths")
            continue
        if name not in found:
            problems.append(f"{label} maps to selector {name!r}, which pull-request.yml does not define")
            continue
        expected = included(found[name])
        if paths is None or set(paths) != expected:
            problems.append(f"{label} paths {sorted(paths or [])} differ from selector {name!r} {sorted(expected)}")
    run_all_on = recipe.get("run_all_on") or []
    for entry in REQUIRED_RUN_ALL_ON:
        if entry not in run_all_on:
            problems.append(f"run_all_on lacks {entry}")
    return problems


def main(argv):
    parser = argparse.ArgumentParser(description="Check the recipe's path rules against CI's selectors.")
    parser.add_argument("--recipe", default=".freeside/verify.json")
    parser.add_argument("--workflow", default=".github/workflows/pull-request.yml")
    parser.add_argument("--root", default=".", type=Path)
    args = parser.parse_args(argv)
    try:
        with open(args.recipe, encoding="utf-8") as f:
            recipe = json.load(f)
        with open(args.workflow, encoding="utf-8") as f:
            workflow_text = f.read()
        found = selectors(workflow_text)
        suite_entries = suite_map(workflow_text)
    except (OSError, ValueError) as err:
        print(f"check-recipe-selectors: {err}", file=sys.stderr)
        return 2
    if not isinstance(recipe, dict) or not found:
        print("check-recipe-selectors: no recipe object or no select_component calls", file=sys.stderr)
        return 2
    problems = disagreements(recipe, found)
    try:
        problems.extend(suite_map_problems(suite_entries, found.get("scripts", []), args.root))
    except OSError as err:
        print(f"check-recipe-selectors: {err}", file=sys.stderr)
        return 2
    for problem in problems:
        print(f"check-recipe-selectors: {problem}", file=sys.stderr)
    if problems:
        return 1
    print(f"recipe paths agree with {len(found)} CI selectors")
    if suite_entries:
        print(f"{len(suite_entries)} suite map entries match the tree")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
