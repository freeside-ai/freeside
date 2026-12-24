#!/usr/bin/env bash
# test-check-recipe-selectors.sh — fixtures for the recipe selector check.
#
# Writes a synthetic recipe and pull-request workflow per case, with no git
# and no network, runs scripts/check-recipe-selectors.py against them, and
# asserts the PR workflow runs the check on every pull request. It also runs
# the real select step from pull-request.yml against stubbed file lists to
# check README exclusions, per-workflow scoping, and scripts_mac_installer
# wiring. Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
CHECK=$SCRIPT_DIR/check-recipe-selectors.py

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

pass=0
fail=0
case_number=0
CASE=''
DIR=''
OUT=''
RC=0

# begin_case <name> starts a case with a fresh directory holding the
# baseline workflow. Its selectors are a cut-down copy of the real ones,
# including a continuation line and a shell line shlex can't split.
begin_case() {
  case_number=$((case_number + 1))
  CASE=$(printf '%02d %s' "$case_number" "$1")
  echo "case: $CASE"
  DIR=$TMP/case-$case_number
  mkdir -p "$DIR"
  cat >"$DIR/workflow.yml" <<'YML'
        run: |
          # It's a comment with one apostrophe.
          select_component() {
            local component=$1 selected=false
          }
          select_component daemon daemon/ scripts/check.sh \
            images/agent-claude/ '!daemon/README.md'
          select_component app app/ api/openapi.yaml '!app/README.md'
          select_component scripts scripts/ .githooks/
          select_component vocabulary daemon/ app/ scripts/
YML
}

# recipe writes stdin as the case's recipe.
recipe() {
  cat >"$DIR/recipe.json"
}

# agreeing writes a recipe whose paths match the baseline workflow.
agreeing() {
  recipe <<'JSON'
{
  "commands": [
    ["bash", "scripts/check.sh", "scripts", "tier-a-paths", "recipe-selectors", "test-guards"],
    {"argv": ["bash", "scripts/check.sh", "daemon", "build"],
     "paths": ["images/agent-claude/", "daemon/", "scripts/check.sh"]},
    {"argv": ["env", "X=1", "bash", "scripts/check.sh", "app", "test"], "room": "macos_host",
     "paths": ["app/", "api/openapi.yaml"]},
    {"argv": ["bash", "scripts/check.sh", "scripts", "syntax", "suites"],
     "paths": ["scripts/", ".githooks/"]},
    {"argv": ["bash", "scripts/check.sh", "scripts", "vocabulary"],
     "paths": ["daemon/", "app/", "scripts/"]},
    {"argv": ["bash", "scripts/verify-range-check.sh"], "history": true}
  ],
  "run_all_on": [".freeside/verify.json", "scripts/check.sh", ".github/workflows/"]
}
JSON
}

# edit_recipe <python expression> rewrites the recipe through `r`.
edit_recipe() {
  python3 - "$DIR/recipe.json" "$1" <<'PY'
import json, sys
path, expr = sys.argv[1], sys.argv[2]
with open(path) as f:
    r = json.load(f)
exec(expr)
with open(path, "w") as f:
    json.dump(r, f)
PY
}

run_check() {
  set +e
  OUT=$(python3 "$CHECK" --recipe "$DIR/recipe.json" --workflow "$DIR/workflow.yml" 2>&1)
  RC=$?
  set -e
}

report_failure() {
  fail=$((fail + 1))
  echo "FAIL [$CASE]: $*"
  printf '%s\n' "$OUT" | sed 's/^/    | /'
}

assert_rc() {
  if [ "$RC" -eq "$1" ]; then
    pass=$((pass + 1))
  else
    report_failure "expected exit $1, got $RC"
  fi
}

assert_contains() {
  if printf '%s\n' "$OUT" | grep -qF -- "$1"; then
    pass=$((pass + 1))
  else
    report_failure "expected output to contain: $1"
  fi
}

begin_case "paths that equal their selectors as sets pass"
agreeing
run_check
assert_rc 0
assert_contains 'recipe paths agree with 4 CI selectors'

begin_case "a path the selector has and the command lacks fails"
agreeing
edit_recipe 'r["commands"][1]["paths"].remove("images/agent-claude/")'
run_check
assert_rc 1
assert_contains "differ from selector 'daemon'"

begin_case "a path the command has and the selector lacks fails"
agreeing
edit_recipe 'r["commands"][2]["paths"].append("docs/")'
run_check
assert_rc 1
assert_contains "differ from selector 'app'"

begin_case "a selector entry the recipe lacks fails"
agreeing
sed -i.bak 's|select_component app app/ api/openapi.yaml|& app/extra.json|' "$DIR/workflow.yml"
run_check
assert_rc 1
assert_contains "differ from selector 'app'"

begin_case "a mapped command with no paths fails"
agreeing
edit_recipe 'del r["commands"][3]["paths"]'
run_check
assert_rc 1
assert_contains "differ from selector 'scripts'"

begin_case "an always-run scripts step with paths fails"
agreeing
edit_recipe 'r["commands"][0] = {"argv": r["commands"][0], "paths": ["scripts/"]}'
run_check
assert_rc 1
assert_contains 'maps to no CI selector, so it must carry no paths'

begin_case "a command outside check.sh with paths fails"
agreeing
edit_recipe 'r["commands"][5]["paths"] = ["daemon/"]'
run_check
assert_rc 1
assert_contains 'maps to no CI selector, so it must carry no paths'

begin_case "scripts steps CI runs on different triggers can't share a command"
agreeing
edit_recipe 'r["commands"][3]["argv"].append("vocabulary")'
run_check
assert_rc 1
assert_contains 'mixes scripts steps CI runs on different triggers'

begin_case "every scripts step in one command fails"
agreeing
edit_recipe 'r["commands"][3]["argv"] = ["bash", "scripts/check.sh", "scripts"]'
run_check
assert_rc 1
assert_contains 'runs every scripts step'

begin_case "an unknown check.sh component fails"
agreeing
edit_recipe 'r["commands"][1]["argv"][2] = "nope"'
run_check
assert_rc 1
assert_contains "names unknown check.sh component 'nope'"

begin_case "a selector the workflow doesn't define fails"
agreeing
edit_recipe 'r["commands"].append({"argv": ["bash", "scripts/check.sh", "docs"], "paths": ["docs/plan.md"]})'
run_check
assert_rc 1
assert_contains "maps to selector 'docs', which pull-request.yml does not define"

begin_case "run_all_on without the workflows directory fails"
agreeing
edit_recipe 'r["run_all_on"].remove(".github/workflows/")'
run_check
assert_rc 1
assert_contains 'run_all_on lacks .github/workflows/'

begin_case "run_all_on without check.sh fails"
agreeing
edit_recipe 'del r["run_all_on"][1]'
run_check
assert_rc 1
assert_contains 'run_all_on lacks scripts/check.sh'

begin_case "a key in another case fails, since the daemon would read it"
agreeing
edit_recipe 'r["commands"][0] = {"argv": r["commands"][0], "room": "project_image", "Paths": ["app/"]}'
run_check
assert_rc 1
assert_contains "carries key 'Paths'"

begin_case "a recipe key in another case fails"
agreeing
edit_recipe 'r["Run_All_On"] = r.pop("run_all_on")'
run_check
assert_rc 1
assert_contains "recipe carries key 'Run_All_On'"

begin_case "a recipe that carries an exclusion fails"
agreeing
edit_recipe 'r["commands"][1]["paths"].append("!daemon/README.md")'
run_check
assert_rc 1
assert_contains "differ from selector 'daemon'"

begin_case "an exclusion naming a directory fails"
agreeing
sed -i.bak "s|'!daemon/README.md'|'!daemon/'|" "$DIR/workflow.yml"
run_check
assert_rc 1
assert_contains "selector 'daemon' excludes 'daemon/', which is not an exact README.md path"

begin_case "an exclusion naming a file other than README.md fails"
agreeing
sed -i.bak "s|'!daemon/README.md'|'!daemon/main.go'|" "$DIR/workflow.yml"
run_check
assert_rc 1
assert_contains "selector 'daemon' excludes 'daemon/main.go', which is not an exact README.md path"

begin_case "workflow entries in selectors pass when omitted from command paths"
agreeing
sed -i.bak "s|'!daemon/README.md'|& .github/workflows/daemon-ci.yml|" "$DIR/workflow.yml"
sed -i.bak "s|select_component scripts scripts/ .githooks/|& .github/workflows/|" "$DIR/workflow.yml"
run_check
assert_rc 0
assert_contains 'recipe paths agree with 4 CI selectors'

begin_case "a workflow file in a command's paths fails even when the selector lists it"
agreeing
sed -i.bak "s|'!daemon/README.md'|& .github/workflows/daemon-ci.yml|" "$DIR/workflow.yml"
edit_recipe 'r["commands"][1]["paths"].append(".github/workflows/daemon-ci.yml")'
run_check
assert_rc 1
assert_contains "differ from selector 'daemon'"

begin_case "a workflow directory in a command's paths fails even when the selector lists it"
agreeing
sed -i.bak "s|select_component scripts scripts/ .githooks/|& .github/workflows/|" "$DIR/workflow.yml"
edit_recipe 'r["commands"][3]["paths"].append(".github/workflows/")'
run_check
assert_rc 1
assert_contains "differ from selector 'scripts'"

begin_case "a workflow exclusion fails as a non-README.md exclusion"
agreeing
sed -i.bak "s|'!daemon/README.md'|& '!.github/workflows/daemon-ci.yml'|" "$DIR/workflow.yml"
run_check
assert_rc 1
assert_contains "selector 'daemon' excludes '.github/workflows/daemon-ci.yml', which is not an exact README.md path"

begin_case "a workflow entry with glob characters fails"
agreeing
sed -i.bak "s|'!daemon/README.md'|& '.github/workflows/*.yml'|" "$DIR/workflow.yml"
run_check
assert_rc 1
assert_contains "selector 'daemon' workflow entry '.github/workflows/*.yml' contains glob characters"

begin_case "a selector defined twice is an input error"
agreeing
echo '          select_component app app/' >>"$DIR/workflow.yml"
run_check
assert_rc 2
assert_contains 'selector app is defined twice'

begin_case "a workflow with no selectors is an input error"
agreeing
echo 'on: pull_request' >"$DIR/workflow.yml"
run_check
assert_rc 2
assert_contains 'no select_component calls'

begin_case "a missing recipe is an input error"
run_check
assert_rc 2
assert_contains 'recipe.json'

begin_case "the PR workflow runs the check unconditionally and requires it"
set +e
OUT=$(python3 - "$SCRIPT_DIR/.." 2>&1 <<'PY'
import re
import sys
from pathlib import Path

root = Path(sys.argv[1])
workflow = (root / '.github/workflows/recipe-selectors.yml').read_text()
assert '  workflow_call:' in workflow
assert '  contents: read' in workflow
assert 'group: recipe-selectors-${{' in workflow
assert '        run: bash scripts/check.sh scripts recipe-selectors\n' in workflow
assert not re.search(r'^\s+if:', workflow, re.M)
caller = (root / '.github/workflows/pull-request.yml').read_text()
jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)', caller, re.M | re.S))
job_lines = [line.strip() for line in jobs['recipe-selectors'].splitlines()
             if line.strip() and not line.lstrip().startswith('#')]
assert job_lines == ['uses: ./.github/workflows/recipe-selectors.yml'], job_lines
assert '      - recipe-selectors\n' in jobs['required']
assert '    if: always()\n' in jobs['required']
assert '"recipe-selectors"' in jobs['required'].split('keys ==')[1].split(']')[0]
assert '.["recipe-selectors"].result == "success"' in jobs['required']
print('PASS: recipe-selectors workflow is unconditional and required')
PY
)
RC=$?
set -e
assert_rc 0
assert_contains 'PASS: recipe-selectors workflow is unconditional and required'

begin_case "the real select step skips component README files and nothing else"
set +e
OUT=$(python3 - "$SCRIPT_DIR/.." 2>&1 <<'PY'
import os
import subprocess
import sys
import tempfile
from pathlib import Path

root = Path(sys.argv[1])
caller = (root / '.github/workflows/pull-request.yml').read_text()
body = caller.split('        run: |\n', 1)[1].split('\n  daemon:', 1)[0]
script = """if (( BASH_VERSINFO[0] < 4 )); then
mapfile() {
  [[ $1 == -t && $2 == files ]] || return 1
  files=()
  while IFS= read -r line; do files[${#files[@]}]=$line; done
}
fi
""" + '\n'.join(line[10:] for line in body.splitlines())
app_readmes = ['app/README.md', 'app/Sources/README.md', 'app/Tests/README.md', 'app/CommentTools/README.md']
cases = [
    (['daemon/README.md'], False, False, False),
    (app_readmes, False, False, False),
    (['daemon/internal/inference/triager_prompt.md'], True, False, True),
    (['daemon/internal/importer/testdata/x.md'], True, False, True),
    (['app/Sources/FreesideCore/Fonts/LICENSE-SourceSerif.md'], False, True, True),
    (['app/Sources/FreesideCore/Fonts/README.md'], False, True, True),
    (['daemon/README.md', 'daemon/main.go'], True, False, True),
    (['app/README.md', 'app/Sources/FreesideCore/X.swift'], False, True, True),
]
failures = []
with tempfile.TemporaryDirectory() as temporary:
    directory = Path(temporary)
    fake = directory / 'gh'
    fake.write_text('#!/bin/sh\nprintf "%s\\n" "$CHANGED_PATHS"\n')
    fake.chmod(0o755)
    output = directory / 'outputs'
    for paths, daemon, app, convergence in cases:
        output.write_text('')
        env = dict(os.environ, PATH=str(directory) + os.pathsep + os.environ['PATH'],
                   CHANGED_PATHS='\n'.join(paths), CHANGED_FILES=str(len(paths)),
                   GITHUB_OUTPUT=str(output), GITHUB_REPOSITORY='freeside-ai/freeside', PR='1')
        result = subprocess.run(['bash', '-c', script], env=env, capture_output=True, text=True)
        if result.returncode != 0:
            failures.append(f'{paths}: exit {result.returncode}: {result.stderr}')
            continue
        selected = dict(line.split('=', 1) for line in output.read_text().splitlines())
        expected = {'daemon': daemon, 'app': app, 'convergence': convergence, 'vocabulary': True}
        for component, want in expected.items():
            if selected.get(component) != str(want).lower():
                failures.append(f'{paths}: {component}={selected.get(component)}, want {str(want).lower()}')
for failure in failures:
    print('FAIL: ' + failure)
if not failures:
    print('PASS: select step skips exactly the listed README files')
sys.exit(1 if failures else 0)
PY
)
RC=$?
set -e
assert_rc 0
assert_contains 'PASS: select step skips exactly the listed README files'

begin_case "the real select step scopes workflow files and scripts_mac_installer"
set +e
OUT=$(python3 - "$SCRIPT_DIR/.." 2>&1 <<'PY'
import os
import subprocess
import sys
import tempfile
from pathlib import Path

root = Path(sys.argv[1])
caller = (root / '.github/workflows/pull-request.yml').read_text()
body = caller.split('        run: |\n', 1)[1].split('\n  daemon:', 1)[0]
script = """if (( BASH_VERSINFO[0] < 4 )); then
mapfile() {
  [[ $1 == -t && $2 == files ]] || return 1
  files=()
  while IFS= read -r line; do files[${#files[@]}]=$line; done
}
fi
""" + '\n'.join(line[10:] for line in body.splitlines())
components = ('daemon', 'app', 'api', 'docs', 'scripts', 'convergence', 'vocabulary')
all_components = set(components)
cases = [
    (['.github/workflows/daemon-ci.yml'], None, {'daemon', 'scripts'}, False, False),
    (['.github/workflows/app-ci.yml'], None, {'app', 'scripts'}, False, False),
    (['.github/workflows/api-ci.yml'], None, {'api', 'scripts'}, False, False),
    (['.github/workflows/docs-ci.yml'], None, {'docs', 'scripts'}, False, False),
    (['.github/workflows/convergence-ci.yml'], None, {'convergence', 'scripts'}, False, False),
    (['.github/workflows/vocabulary-ci.yml'], None, {'vocabulary', 'scripts'}, False, False),
    (['.github/workflows/scripts-ci.yml'], None, {'scripts'}, True, False),
    (['.github/workflows/pull-request.yml'], None, all_components, True, False),
    (['.github/workflows/tier-a-paths.yml'], None, {'scripts'}, False, False),
    (['.github/workflows/daemon-vuln.yml'], None, {'scripts'}, False, False),
    (['.github/workflows/new-check.yml'], None, {'scripts'}, False, False),
    (['scripts/check.sh'], None, all_components, False, False),
    (['app/scripts/install-mac-app.sh'], None, {'app', 'scripts', 'convergence', 'vocabulary'}, True, False),
    (['scripts/test-install-mac-app.sh'], None, {'scripts', 'vocabulary'}, True, False),
    (['scripts/test-install-ios-app.sh'], None, {'scripts', 'vocabulary'}, True, False),
    (['app/Apps/iOS/Info.plist'], None, {'app', 'scripts', 'convergence', 'vocabulary'}, True, False),
    (['app/Freeside.xcodeproj/project.pbxproj'], None, {'app', 'scripts', 'convergence', 'vocabulary'}, True, False),
    (['.githooks/commit-msg'], None, {'scripts'}, False, False),
    (['.github/workflows/daemon-ci.yml', 'app/scripts/install-mac-app.sh'], None,
     {'daemon', 'app', 'scripts', 'convergence', 'vocabulary'}, True, False),
    (['daemon/cmd/freesided/main.go'], None, {'daemon', 'convergence', 'vocabulary'}, False, True),
    (['daemon/cmd/freesided/main.go', 'app/Sources/FreesideCore/X.swift'], None,
     {'daemon', 'app', 'convergence', 'vocabulary'}, False, False),
    (['app/Sources/FreesideCore/X.swift'], None, {'app', 'convergence', 'vocabulary'}, False, False),
    (['scripts/daemon-test-shards.py'], None, {'daemon', 'scripts', 'vocabulary'}, False, False),
    (['scripts/check-recipe-selectors.py'], None, {'scripts', 'vocabulary'}, False, False),
    (['.claude/skills/plan-wave/SKILL.md'], None, {'scripts'}, False, False),
    (['.agents/skills/plan-wave/SKILL.md'], None, {'scripts'}, False, False),
    (['skills/example.md'], None, {'scripts'}, False, False),
    (['mise.toml'], None, {'scripts'}, False, False),
    (['mise.lock'], None, {'scripts'}, False, False),
    (['prompts/example.md'], None, {'daemon', 'vocabulary'}, False, False),
    (['README.md'], 3000, all_components, True, False),
]
failures = []
with tempfile.TemporaryDirectory() as temporary:
    directory = Path(temporary)
    fake = directory / 'gh'
    fake.write_text('#!/bin/sh\nprintf "%s\\n" "$CHANGED_PATHS"\n')
    fake.chmod(0o755)
    output = directory / 'outputs'
    for paths, changed_count, wanted, mac_installer, darwin_in_convergence in cases:
        output.write_text('')
        count = len(paths) if changed_count is None else changed_count
        env = dict(os.environ, PATH=str(directory) + os.pathsep + os.environ['PATH'],
                   CHANGED_PATHS='\n'.join(paths), CHANGED_FILES=str(count),
                   GITHUB_OUTPUT=str(output), GITHUB_REPOSITORY='freeside-ai/freeside', PR='1')
        result = subprocess.run(['bash', '-c', script], env=env, capture_output=True, text=True)
        if result.returncode != 0:
            failures.append(f'{paths}: exit {result.returncode}: {result.stderr}')
            continue
        selected = dict(line.split('=', 1) for line in output.read_text().splitlines())
        expected = {c: str(c in wanted).lower() for c in components}
        expected['scripts_mac_installer'] = str(mac_installer).lower()
        expected['darwin_in_convergence'] = str(darwin_in_convergence).lower()
        for key, want in expected.items():
            if selected.get(key) != want:
                failures.append(f'{paths}: {key}={selected.get(key)}, want {want}')
for failure in failures:
    print('FAIL: ' + failure)
if not failures:
    print('PASS: select step scopes workflow files and scripts_mac_installer')
sys.exit(1 if failures else 0)
PY
)
RC=$?
set -e
assert_rc 0
assert_contains 'PASS: select step scopes workflow files and scripts_mac_installer'

begin_case "pull-request.yml and scripts-ci.yml wire mac_installer and keep narrowed installer-input parity"
set +e
OUT=$(python3 - "$SCRIPT_DIR/.." 2>&1 <<'PY'
import re
import shlex
import sys
from pathlib import Path

root = Path(sys.argv[1])
caller = (root / '.github/workflows/pull-request.yml').read_text()
scripts_ci = (root / '.github/workflows/scripts-ci.yml').read_text()

caller_jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)', caller, re.M | re.S))
assert '      scripts_mac_installer: ${{ steps.select.outputs.scripts_mac_installer }}\n' in caller_jobs['select']
scripts_job = [line.strip() for line in caller_jobs['scripts'].splitlines()
               if line.strip() and not line.lstrip().startswith('#')]
assert scripts_job == [
    'needs: select',
    "if: needs.select.outputs.scripts == 'true'",
    'uses: ./.github/workflows/scripts-ci.yml',
    'with:',
    "mac_installer: ${{ needs.select.outputs.scripts_mac_installer == 'true' }}",
    "macos_runner: ${{ needs.select.outputs.macos_runner }}",
], scripts_job

workflow_call = re.search(r'^  workflow_call:\n(.*?)(?=^\S|\Z)', scripts_ci, re.M | re.S)
assert workflow_call, 'missing workflow_call in scripts-ci.yml'
call_body = workflow_call.group(1)
mac_input = re.search(r'^    inputs:\n(.*?)(?=^    \S|\Z)', call_body, re.M | re.S)
assert mac_input, 'missing workflow_call.inputs in scripts-ci.yml'
mac_block = re.search(r'^      mac_installer:\n(.*?)(?=^      \S|\Z)', mac_input.group(1), re.M | re.S)
assert mac_block, 'missing workflow_call.inputs.mac_installer in scripts-ci.yml'
assert '        type: boolean\n' in mac_block.group(1), mac_block.group(1)
assert '        default: true\n' in mac_block.group(1), mac_block.group(1)

scripts_jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)', scripts_ci, re.M | re.S))
assert "    if: github.event_name != 'push' && inputs.mac_installer\n" in scripts_jobs['mac-installer'], (
    scripts_jobs['mac-installer']
)
assert not re.search(r'^    if:', scripts_jobs['test'], re.M), scripts_jobs['test']
assert not re.search(r'^    if:', scripts_jobs['trackercollect'], re.M), scripts_jobs['trackercollect']

joined = re.sub(r'\\\n', ' ', caller)
scripts_selector = re.search(r'^\s*select_component scripts (.+)$', joined, re.M)
assert scripts_selector, 'missing select_component scripts'
scripts_paths = shlex.split(scripts_selector.group(1), comments=True)
mac_match = re.search(
    r'scripts_mac_installer=false\n\s*if \[\[ \$select_all == true \]\] \|\| changed_under ([^;]+); then',
    joined,
)
assert mac_match, 'missing scripts_mac_installer changed_under guard'
mac_paths = shlex.split(mac_match.group(1), comments=True)
expected_mac = {
    'app/scripts/',
    'scripts/test-install-mac-app.sh',
    'scripts/test-install-ios-app.sh',
    'app/Apps/iOS/Info.plist',
    'app/Freeside.xcodeproj/project.pbxproj',
    '.github/workflows/scripts-ci.yml',
}
assert len(mac_paths) == len(set(mac_paths)), mac_paths
assert set(mac_paths) == expected_mac, (sorted(mac_paths), sorted(expected_mac))
for path in mac_paths:
    assert f'!{path}' not in scripts_paths and any(
        (pattern.endswith('/') and path.startswith(pattern)) or path == pattern
        for pattern in scripts_paths
        if not pattern.startswith('!')
    ), (path, scripts_paths)
print('PASS: mac_installer wiring and narrowed installer-input parity match')
PY
)
RC=$?
set -e
assert_rc 0
assert_contains 'PASS: mac_installer wiring and narrowed installer-input parity match'

echo
echo "passed $pass assertion(s), failed $fail"
[ "$fail" -eq 0 ]
