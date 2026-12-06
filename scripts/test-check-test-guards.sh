#!/usr/bin/env bash
# test-check-test-guards.sh — fixtures for the test-growth guards check.
#
# Builds synthetic repo roots (an AGENTS.md, Go test and store files, and
# screenshot digest files) with no git and no network, runs
# scripts/check-test-guards.py against them, and asserts the PR workflow runs
# the check on every pull request. Exit code: 0 when every assertion passes,
# 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
CHECK=$SCRIPT_DIR/check-test-guards.py

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

pass=0
fail=0
case_number=0
CASE=''
ROOT=''
OUT=''
RC=0

begin_case() {
  case_number=$((case_number + 1))
  CASE=$(printf '%02d %s' "$case_number" "$1")
  echo "case: $CASE"
  ROOT=$TMP/case-$case_number
  mkdir -p "$ROOT/daemon/internal/store" \
    "$ROOT/daemon/internal/prompt" \
    "$ROOT/app/Tests/FreesideCoreTests/Resources" \
    "$ROOT/scripts"
  cat >"$ROOT/AGENTS.md" <<'MD'
# Project

### Tier A Paths

All under `daemon/`:

- **Gate:** `internal/store/gate.go`.
MD
  cat >"$ROOT/daemon/internal/store/existing_claims_test.go" <<'GO'
package store
GO
  cat >"$ROOT/daemon/internal/store/ordinary_test.go" <<'GO'
package store

const q = "UPDATE tasks SET state = 'done'"
GO
  cat >"$ROOT/daemon/internal/store/ordinary.go" <<'GO'
package store

func decode() error {
	return errRowInconsistent
}
GO
  cat >"$ROOT/daemon/internal/prompt/existing_test.go" <<'GO'
package prompt

import "strings"

func TestExistingPromptFormat() {
	_ = strings.Contains("a", "a")
	_ = strings.Contains("b", "b")
	_ = strings.Contains("c", "c")
}
GO
  cat >"$ROOT/app/Tests/FreesideCoreTests/Resources/ScreenshotDigests-main.json" <<'JSON'
{
  "a": "1",
  "b": "2"
}
JSON
}

run_check() {
  set +e
  OUT=$(python3 "$CHECK" --root "$ROOT" "$@" 2>&1)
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

assert_not_contains() {
  if printf '%s\n' "$OUT" | grep -qF -- "$1"; then
    report_failure "expected output not to contain: $1"
  else
    pass=$((pass + 1))
  fi
}

assert_files_equal() {
  if cmp -s "$1" "$2"; then
    pass=$((pass + 1))
  else
    report_failure "expected $1 and $2 to be byte-identical"
  fi
}

begin_case "init writes baseline and clean check passes"
run_check --init
assert_rc 0
run_check
assert_rc 0
assert_contains 'check-test-guards: ok'
assert_not_contains 'notice:'

begin_case "guard 1 fails on new claims or clauses test file"
run_check --init
assert_rc 0
cat >"$ROOT/daemon/internal/store/new_claims_test.go" <<'GO'
package store
GO
cat >"$ROOT/daemon/internal/prompt/rule_clauses2_test.go" <<'GO'
package prompt
GO
run_check
assert_rc 1
assert_contains 'claims_clauses_files: daemon/internal/store/new_claims_test.go'
assert_contains 'claims_clauses_files: daemon/internal/prompt/rule_clauses2_test.go'

begin_case "guard 2 fails on new non-Tier-A store raw mutation and exempts Tier A sibling"
run_check --init
assert_rc 0
cat >"$ROOT/daemon/internal/store/gate_test.go" <<'GO'
package store

const q1 = "DELETE FROM gate_rows"
GO
cat >"$ROOT/daemon/internal/store/gate_internal_test.go" <<'GO'
package store

const q2 = "UPDATE gate_rows SET ok = 1"
GO
run_check
assert_rc 0
cat >"$ROOT/daemon/internal/store/other_test.go" <<'GO'
package store

const q3 = "UPDATE other_rows SET ok = 1"
GO
run_check
assert_rc 1
assert_contains 'store_raw_mutation_tests: daemon/internal/store/other_test.go'
assert_not_contains 'gate_test.go'
assert_not_contains 'gate_internal_test.go'

begin_case "guard 3 fails on higher errRowInconsistent count and exempts Tier A file"
run_check --init
assert_rc 0
cat >"$ROOT/daemon/internal/store/gate.go" <<'GO'
package store

func gateDecode() error {
	_ = errRowInconsistent
	return errRowInconsistent
}
GO
run_check
assert_rc 0
cat >"$ROOT/daemon/internal/store/ordinary.go" <<'GO'
package store

func decode() error {
	_ = errRowInconsistent
	return errRowInconsistent
}
GO
run_check
assert_rc 1
assert_contains 'store_row_inconsistent: daemon/internal/store/ordinary.go'
assert_not_contains 'gate.go'

begin_case "guard 4 allows two strings.Contains calls and fails at three"
run_check --init
assert_rc 0
cat >"$ROOT/daemon/internal/prompt/two_test.go" <<'GO'
package prompt

import "strings"

func TestTwoPromptChecks() {
	_ = strings.Contains("a", "a")
	_ = strings.Contains("b", "b")
}
GO
run_check
assert_rc 0
cat >"$ROOT/daemon/internal/prompt/three_test.go" <<'GO'
package prompt

import "strings"

func TestThreeInstructionChecks() {
	_ = strings.Contains("a", "a")
	_ = strings.Contains("b", "b")
	_ = strings.Contains("c", "c")
}
GO
run_check
assert_rc 1
assert_contains 'prompt_prose_tests: daemon/internal/prompt/three_test.go'
assert_not_contains 'two_test.go'

begin_case "guard 5 fails when screenshot digest total increases"
run_check --init
assert_rc 0
cat >"$ROOT/app/Tests/FreesideCoreTests/Resources/ScreenshotDigests-extra.json" <<'JSON'
{
  "c": "3"
}
JSON
run_check
assert_rc 1
assert_contains 'screenshot_digests:'
assert_contains '3 entries exceeds baseline 2'

begin_case "deleted baseline file passes with stale notice and update tightens baseline"
run_check --init
assert_rc 0
rm "$ROOT/daemon/internal/store/existing_claims_test.go"
cat >"$ROOT/app/Tests/FreesideCoreTests/Resources/ScreenshotDigests-main.json" <<'JSON'
{
  "a": "1"
}
JSON
run_check
assert_rc 0
assert_contains 'stale baseline entry: claims_clauses_files: daemon/internal/store/existing_claims_test.go'
assert_contains 'stale baseline entry: screenshot_digests: baseline 2, now 1'
run_check --update
assert_rc 0
run_check
assert_rc 0
assert_not_contains 'stale baseline entry'

begin_case "update refuses growth and leaves baseline byte-identical"
run_check --init
assert_rc 0
cp "$ROOT/scripts/test-guards-baseline.json" "$TMP/before.json"
cat >"$ROOT/daemon/internal/store/added_claims_test.go" <<'GO'
package store
GO
run_check --update
assert_rc 1
assert_contains 'claims_clauses_files: daemon/internal/store/added_claims_test.go'
assert_files_equal "$TMP/before.json" "$ROOT/scripts/test-guards-baseline.json"

begin_case "init refuses when baseline already exists"
run_check --init
assert_rc 0
cp "$ROOT/scripts/test-guards-baseline.json" "$TMP/existing.json"
run_check --init
assert_rc 2
assert_contains 'baseline already exists'
assert_files_equal "$TMP/existing.json" "$ROOT/scripts/test-guards-baseline.json"

begin_case "missing baseline exits 2"
run_check
assert_rc 2
assert_contains 'test-guards-baseline.json'

begin_case "failed Tier A lookup exits 2"
run_check --init
assert_rc 0
rm "$ROOT/AGENTS.md"
run_check
assert_rc 2
assert_contains 'tier-a-lookup.sh failed'

begin_case "nested git checkouts are pruned from the scan"
run_check --init
assert_rc 0
mkdir -p "$ROOT/.claude/worktrees/nested/daemon/internal/store"
printf 'gitdir: /tmp/fake-gitdir\n' >"$ROOT/.claude/worktrees/nested/.git"
cat >"$ROOT/.claude/worktrees/nested/daemon/internal/store/nested_claims_test.go" <<'GO'
package store
GO
mkdir -p "$ROOT/nested-clone/.git" "$ROOT/nested-clone/daemon/internal/store"
cat >"$ROOT/nested-clone/daemon/internal/store/cloned_claims_test.go" <<'GO'
package store
GO
run_check
assert_rc 0
assert_contains 'check-test-guards: ok'
assert_not_contains 'nested_claims_test.go'
assert_not_contains 'cloned_claims_test.go'

begin_case "the PR workflow runs the check unconditionally and requires it"
set +e
OUT=$(python3 - "$SCRIPT_DIR/.." 2>&1 <<'PY'
import re
import sys
from pathlib import Path

root = Path(sys.argv[1])
workflow = (root / '.github/workflows/test-guards.yml').read_text()
assert '  workflow_call:' in workflow
assert '  contents: read' in workflow
assert 'group: test-guards-${{' in workflow
assert '        run: bash scripts/check.sh scripts test-guards\n' in workflow
assert not re.search(r'^\s+if:', workflow, re.M)
caller = (root / '.github/workflows/pull-request.yml').read_text()
jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)', caller, re.M | re.S))
job_lines = [line.strip() for line in jobs['test-guards'].splitlines()
             if line.strip() and not line.lstrip().startswith('#')]
assert job_lines == ['uses: ./.github/workflows/test-guards.yml'], job_lines
assert '      - test-guards\n' in jobs['required']
assert '    if: always()\n' in jobs['required']
assert '"test-guards"' in jobs['required'].split('keys ==')[1].split(']')[0]
assert '.["test-guards"].result == "success"' in jobs['required']
print('PASS: test-guards workflow is unconditional and required')
PY
)
RC=$?
set -e
assert_rc 0
assert_contains 'PASS: test-guards workflow is unconditional and required'

echo
echo "passed $pass assertion(s), failed $fail"
[ "$fail" -eq 0 ]
