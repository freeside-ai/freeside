#!/usr/bin/env bash
# test-check-recipe-selectors.sh — fixtures for the recipe selector check.
#
# Writes a synthetic recipe and pull-request workflow per case, with no git
# and no network, and runs scripts/check-recipe-selectors.py against them. It
# also runs the real select step from pull-request.yml against stubbed file
# lists to check README exclusions, per-workflow scoping, scripts_mac_installer
# wiring, and the suites each narrow scripts change runs. Exit code: 0 when
# every assertion passes, 1 otherwise.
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
            prompts/ '!daemon/README.md'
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
     "paths": ["prompts/", "daemon/", "scripts/check.sh"]},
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
  OUT=$(python3 "$CHECK" --recipe "$DIR/recipe.json" --workflow "$DIR/workflow.yml" --root "$DIR" 2>&1)
  RC=$?
  set -e
}

report_failure() {
  fail=$((fail + 1))
  echo "FAIL [$CASE]: $*"
  printf '%s\n' "$OUT" | sed 's/^/    | /'
}

mapped_tree() {
  agreeing
  mkdir -p "$DIR/scripts/lib" "$DIR/app/scripts" "$DIR/.githooks"
  echo 'echo one' >"$DIR/scripts/one.sh"
  echo 'bash scripts/one.sh' >"$DIR/scripts/test-one.sh"
  echo 'echo lib' >"$DIR/scripts/lib/a.sh"
  echo 'echo b' >"$DIR/scripts/lib/b.sh"
  echo 'ls scripts/lib' >"$DIR/scripts/test-lib.sh"
  echo 'suites: test-one.sh test-lib.sh' >"$DIR/scripts/runner.sh"
  cat >>"$DIR/workflow.yml" <<'YML'
          select_suites() {
            local names=$1
          }
          select_suites "test-one.sh" scripts/one.sh \
            scripts/test-one.sh
          select_suites "test-lib.sh" scripts/lib/ '!scripts/lib/b.sh'
YML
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
edit_recipe 'r["commands"][1]["paths"].remove("prompts/")'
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

begin_case "a suite map that matches the tree passes"
mapped_tree
run_check
assert_rc 0
assert_contains '2 suite map entries match the tree'

begin_case "a mapped suite that doesn't exist fails"
mapped_tree
rm "$DIR/scripts/test-one.sh"
run_check
assert_rc 1
assert_contains 'entry for scripts/one.sh lists scripts/test-one.sh, which is not a suite'
assert_contains 'names scripts/test-one.sh, which is not an existing file'

begin_case "a mapped script that doesn't exist fails"
mapped_tree
rm "$DIR/scripts/one.sh"
run_check
assert_rc 1
assert_contains 'names scripts/one.sh, which is not an existing file'

begin_case "a mapped directory that doesn't exist fails"
mapped_tree
rm -r "$DIR/scripts/lib"
run_check
assert_rc 1
assert_contains 'names scripts/lib/, which is not an existing directory'
assert_contains 'names !scripts/lib/b.sh, which is not an existing file'

begin_case "a suite map exclusion naming a directory fails"
mapped_tree
sed -i.bak "s|'!scripts/lib/b.sh'|'!scripts/lib/'|" "$DIR/workflow.yml"
run_check
assert_rc 1
assert_contains 'names !scripts/lib/, which is not an existing file'

begin_case "a mapped path outside the scripts selector fails"
mapped_tree
mkdir -p "$DIR/docs"
echo 'text' >"$DIR/docs/a.md"
echo '          select_suites "test-one.sh" docs/a.md' >>"$DIR/workflow.yml"
run_check
assert_rc 1
assert_contains 'names docs/a.md, which the scripts selector does not select'

begin_case "a suite outside an entry that names its script fails"
mapped_tree
echo 'bash ./scripts/one.sh' >"$DIR/scripts/test-other.sh"
run_check
assert_rc 1
assert_contains 'entry for scripts/one.sh lacks scripts/test-other.sh, which names scripts/one.sh'

begin_case "a suite outside an entry that names its directory fails"
mapped_tree
echo 'find scripts/lib -type f' >"$DIR/scripts/test-other.sh"
run_check
assert_rc 1
assert_contains 'entry for scripts/lib/ lacks scripts/test-other.sh, which names scripts/lib/'

begin_case "a longer name that contains a mapped script's name passes"
mapped_tree
echo 'bash scripts/another-one.sh; bash scripts/one.shell' >"$DIR/scripts/test-other.sh"
run_check
assert_rc 0

for user in scripts/user.py scripts/lib/a.sh app/scripts/user.sh .githooks/pre-commit; do
  begin_case "a mapped script that $user names fails"
  mapped_tree
  echo 'scripts/one.sh' >"$DIR/$user"
  run_check
  assert_rc 1
  assert_contains "maps scripts/one.sh, which $user names; remove the entry so CI runs every suite"
done

begin_case "a suite map entry with no paths is an input error"
mapped_tree
echo '          select_suites "test-one.sh"' >>"$DIR/workflow.yml"
run_check
assert_rc 2
assert_contains 'lacks suites or paths'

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

begin_case "the real select step scopes workflow files, scripts_mac_installer, and scripts_suites"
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
    (['.github/workflows/daemon-vuln.yml'], None, {'scripts'}, False, False),
    (['.github/workflows/new-check.yml'], None, {'scripts'}, False, False),
    (['scripts/check.sh'], None, all_components, False, False),
    (['scripts/suite-timings.txt'], None, {'scripts', 'vocabulary'}, False, False),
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
def suites_for(stems):
    return {f'test-{stem}.sh' for stem in stems.split()}


def script_path(stem, extension='sh'):
    return f'scripts/{stem}.{extension}'


skill_suites = suites_for('check-checkpoint check-recipe-selectors check-skill-mirrors freeside-submit link-skills')
workflow_suites = suites_for('daemon-test-shards check-recipe-selectors prune-actions-caches '
                             'check-credential-literals check-blame-ignore-revs check-migration-history '
                             'check-tier-a-paths check-test-guards check-commit-messages check '
                             'check-skill-mirrors runtime-diff ci-run-durations run-repo-guards')
audit_suites = suites_for('merge-result-audit merge-result-audit-terminal')
token_report = script_path('token-report', 'py')
narrowed = [
    (['.claude/skills/plan-wave/SKILL.md'], skill_suites),
    (['.agents/skills/plan-wave/SKILL.md'], skill_suites),
    (['skills/freeside-submit/SKILL.md'], skill_suites),
    (['.github/workflows/daemon-ci.yml'], workflow_suites),
    (['.github/workflows/new-check.yml'], workflow_suites),
    ([token_report], suites_for('token-report')),
    ([script_path('test-token-report')], suites_for('token-report')),
    ([script_path('merge-result-audit')], audit_suites),
    ([script_path('test-merge-result-audit')], audit_suites),
    ([script_path('test-merge-result-audit-terminal')], suites_for('merge-result-audit-terminal')),
    ([script_path('verify-range-check')], suites_for('verify-range-check check-recipe-selectors')),
    (['skills/README.md', '.github/workflows/app-ci.yml', script_path('read-host', 'py')],
     skill_suites | workflow_suites | suites_for('read-host')),
    ([token_report, 'daemon/main.go', 'README.md', 'app/Sources/X.swift'], suites_for('token-report')),
]
full_run = [([path], None) for path in (
    'scripts/check.sh', 'scripts/supervised-paths.sh', 'scripts/trackercollect/main.go',
    'scripts/suite-timings.txt',
    'app/scripts/install-mac-app.sh', '.githooks/commit-msg', 'mise.toml', 'mise.lock',
    'app/Apps/iOS/Info.plist', 'app/Freeside.xcodeproj/project.pbxproj',
    '.github/workflows/pull-request.yml', '.github/workflows/scripts-ci.yml', 'scripts/new-script.sh')] + [
    ([token_report, 'scripts/check.sh'], None),
    (['scripts/new-name.py', token_report], None),
    ([token_report, 'scripts/old-name.py'], None),
    (['.github/workflows/app-ci.yml', '.github/workflows/scripts-ci.yml'], None),
    ([token_report], 3000),
]
suite_cases = [(paths, None, 'true', ' '.join(sorted(suites | {'test-mktemp-templates.sh'})))
               for paths, suites in narrowed]
suite_cases += [(paths, count, 'true', '') for paths, count in full_run]
suite_cases += [(['daemon/main.go', 'README.md'], None, 'false', '')]
failures = [f'{suite} does not exist' for _, _, _, suites in suite_cases for suite in suites.split()
            if not (root / 'scripts' / suite).is_file()]
with tempfile.TemporaryDirectory() as temporary:
    directory = Path(temporary)
    fake = directory / 'gh'
    fake.write_text('#!/bin/sh\nprintf "%s\\n" "$CHANGED_PATHS"\n')
    fake.chmod(0o755)
    output = directory / 'outputs'

    def select(paths, changed_count):
        output.write_text('')
        count = len(paths) if changed_count is None else changed_count
        env = dict(os.environ, PATH=str(directory) + os.pathsep + os.environ['PATH'],
                   CHANGED_PATHS='\n'.join(paths), CHANGED_FILES=str(count),
                   GITHUB_OUTPUT=str(output), GITHUB_REPOSITORY='freeside-ai/freeside', PR='1')
        result = subprocess.run(['bash', '-c', script], env=env, capture_output=True, text=True)
        if result.returncode != 0:
            failures.append(f'{paths}: exit {result.returncode}: {result.stderr}')
        return dict(line.split('=', 1) for line in output.read_text().splitlines())

    for paths, changed_count, wanted, mac_installer, darwin_in_convergence in cases:
        selected = select(paths, changed_count)
        expected = {c: str(c in wanted).lower() for c in components}
        expected['scripts_mac_installer'] = str(mac_installer).lower()
        expected['darwin_in_convergence'] = str(darwin_in_convergence).lower()
        for key, want in expected.items():
            if selected.get(key) != want:
                failures.append(f'{paths}: {key}={selected.get(key)}, want {want}')
    for paths, changed_count, scripts, suites in suite_cases:
        selected = select(paths, changed_count)
        actual = (selected.get('scripts'), selected.get('scripts_suites'))
        if actual != (scripts, suites):
            failures.append(f'{paths}: scripts, scripts_suites={actual}, want {(scripts, suites)}')
for failure in failures:
    print('FAIL: ' + failure)
if not failures:
    print('PASS: select step scopes workflow files, scripts_mac_installer, and scripts_suites')
sys.exit(1 if failures else 0)
PY
)
RC=$?
set -e
assert_rc 0
assert_contains 'PASS: select step scopes workflow files, scripts_mac_installer, and scripts_suites'

begin_case "the real recipe runs only scripts commands for timings and every command for check.sh"
set +e
OUT=$(python3 - "$SCRIPT_DIR/.." 2>&1 <<'PY'
import json
import runpy
import sys
from pathlib import Path

root = Path(sys.argv[1])
selects = runpy.run_path(str(root / 'scripts/check-recipe-selectors.py'))['selects']
recipe = json.loads((root / '.freeside/verify.json').read_text())

def selected(path):
    run_all = selects(recipe['run_all_on'], path)
    for command in recipe['commands']:
        if isinstance(command, list):
            yield command
        elif run_all or 'paths' not in command or selects(command['paths'], path):
            yield command['argv']

steps = set()
for argv in selected('scripts/suite-timings.txt'):
    runner = argv.index('scripts/check.sh')
    assert argv[runner + 1] == 'scripts', argv
    steps.update(argv[runner + 2:])
assert {'suites', 'vocabulary'} <= steps, steps
assert len(list(selected('scripts/check.sh'))) == len(recipe['commands'])
PY
)
RC=$?
set -e
assert_rc 0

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
assert '      scripts_suites: ${{ steps.select.outputs.scripts_suites }}\n' in caller_jobs['select']
scripts_job = [line.strip() for line in caller_jobs['scripts'].splitlines()
               if line.strip() and not line.lstrip().startswith('#')]
assert scripts_job == [
    'needs: select',
    "if: needs.select.outputs.scripts == 'true'",
    'uses: ./.github/workflows/scripts-ci.yml',
    'with:',
    "mac_installer: ${{ needs.select.outputs.scripts_mac_installer == 'true' }}",
    "suites: ${{ needs.select.outputs.scripts_suites }}",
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
suites_block = re.search(r'^      suites:\n(.*?)(?=^      \S|\Z)', mac_input.group(1), re.M | re.S)
assert suites_block, 'missing workflow_call.inputs.suites in scripts-ci.yml'
assert '        type: string\n' in suites_block.group(1), suites_block.group(1)
assert "        default: ''\n" in suites_block.group(1), suites_block.group(1)
conditions = {name: re.findall(r'^    if: (.*)$', job, re.M) for name, job in scripts_jobs.items()}
full_run = ["github.event_name == 'push' || inputs.suites == ''"]
assert conditions['test'] == full_run, conditions
assert conditions['trackercollect'] == full_run, conditions
assert conditions['targeted'] == ["github.event_name != 'push' && inputs.suites != ''"], conditions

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
