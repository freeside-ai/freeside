#!/usr/bin/env bash
# test-check-test-guards.sh — fixtures for the test-growth guards check.
#
# Builds synthetic repo roots (a Tier A path list, Go test and store files, and
# screenshot digest files) with no git and no network, and runs
# scripts/check-test-guards.py against them. Exit code: 0 when every assertion
# passes, 1 otherwise.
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
    "$ROOT/docs" \
    "$ROOT/scripts"
  cat >"$ROOT/docs/tier-a-paths.md" <<'MD'
# Tier A Paths

All under `daemon/`:

- **Gate:** `internal/store/gate.go`, `internal/store/vault*.go`.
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

declare_subjects() {
  python3 - "$ROOT/scripts/test-guards-baseline.json" "$@" <<'PY'
import json
import sys

path, *pairs = sys.argv[1:]
with open(path, encoding="utf-8") as handle:
    baseline = json.load(handle)
baseline["store_test_subjects"].update(pair.split("=", 1) for pair in pairs)
with open(path, "w", encoding="utf-8") as handle:
    json.dump(baseline, handle)
PY
}

write_store_file() {
  printf 'package store\n' >"$ROOT/daemon/internal/store/$1"
}

write_raw_mutation_test() {
  printf 'package store\n\nconst q = "DELETE FROM some_rows"\n' \
    >"$ROOT/daemon/internal/store/$1"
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
write_store_file gate.go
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

begin_case "guard 2 fails on a name that matches a Tier A pattern with no production file"
run_check --init
assert_rc 0
write_raw_mutation_test vault_extra_test.go
run_check
assert_rc 1
assert_contains 'store_raw_mutation_tests: daemon/internal/store/vault_extra_test.go'

begin_case "guard 2 exempts a no-sibling suite once it declares a Tier A subject"
run_check --init
assert_rc 0
write_store_file gate.go
write_raw_mutation_test gate_chain_internal_test.go
run_check
assert_rc 1
assert_contains 'store_raw_mutation_tests: daemon/internal/store/gate_chain_internal_test.go'
assert_contains 'store_test_subjects'
declare_subjects \
  daemon/internal/store/gate_chain_internal_test.go=daemon/internal/store/gate.go
run_check
assert_rc 0
assert_not_contains 'notice:'

begin_case "guard 2 fails on a no-sibling Tier B test, declared or not"
run_check --init
assert_rc 0
write_raw_mutation_test ordinary_listing_test.go
run_check
assert_rc 1
assert_contains 'store_raw_mutation_tests: daemon/internal/store/ordinary_listing_test.go'
declare_subjects \
  daemon/internal/store/ordinary_listing_test.go=daemon/internal/store/ordinary.go
run_check
assert_rc 1
assert_contains 'store_raw_mutation_tests: daemon/internal/store/ordinary_listing_test.go'

begin_case "guard 2 ignores a declared subject that does not exist"
run_check --init
assert_rc 0
write_raw_mutation_test chain_test.go
declare_subjects \
  daemon/internal/store/chain_test.go=daemon/internal/store/vault_missing.go
run_check
assert_rc 1
assert_contains 'store_raw_mutation_tests: daemon/internal/store/chain_test.go'
assert_contains 'stale baseline entry: store_test_subjects: daemon/internal/store/chain_test.go'

begin_case "guard 2 classifies by an existing sibling over a declared subject"
run_check --init
assert_rc 0
write_store_file gate.go
write_store_file plain.go
write_raw_mutation_test plain_test.go
declare_subjects \
  daemon/internal/store/plain_test.go=daemon/internal/store/gate.go
run_check
assert_rc 1
assert_contains 'store_raw_mutation_tests: daemon/internal/store/plain_test.go'
assert_contains 'stale baseline entry: store_test_subjects: daemon/internal/store/plain_test.go'

begin_case "update drops declarations that no longer apply and keeps live ones"
run_check --init
assert_rc 0
write_store_file gate.go
for suite in gone clean sibling live; do
  write_raw_mutation_test "gate_${suite}_test.go"
  declare_subjects \
    "daemon/internal/store/gate_${suite}_test.go=daemon/internal/store/gate.go"
done
run_check
assert_rc 0
assert_not_contains 'notice:'
rm "$ROOT/daemon/internal/store/gate_gone_test.go"
write_store_file gate_clean_test.go
write_store_file vault_sibling.go
mv "$ROOT/daemon/internal/store/gate_sibling_test.go" \
  "$ROOT/daemon/internal/store/vault_sibling_test.go"
declare_subjects \
  daemon/internal/store/vault_sibling_test.go=daemon/internal/store/gate.go
run_check
assert_rc 0
for stale in gate_gone gate_clean vault_sibling; do
  assert_contains "stale baseline entry: store_test_subjects: daemon/internal/store/${stale}_test.go"
done
assert_not_contains 'gate_live_test.go'
run_check --update
assert_rc 0
run_check
assert_rc 0
assert_not_contains 'notice:'
OUT=$(cat "$ROOT/scripts/test-guards-baseline.json")
assert_contains '"daemon/internal/store/gate_live_test.go": "daemon/internal/store/gate.go"'
for stale in gate_gone gate_clean vault_sibling; do
  assert_not_contains "${stale}_test.go"
done

begin_case "a malformed store_test_subjects map exits 2"
run_check --init
assert_rc 0
sed 's/"store_test_subjects": {}/"store_test_subjects": {"a_test.go": 1}/' \
  "$ROOT/scripts/test-guards-baseline.json" >"$TMP/malformed.json"
run_check --baseline "$TMP/malformed.json"
assert_rc 2
assert_contains 'store_test_subjects must map strings to strings'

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

begin_case "guard 4 ignores calls outside matching test bodies"
run_check --init
assert_rc 0
cat >"$ROOT/daemon/internal/prompt/mixed_test.go" <<'GO'
package prompt

import "strings"

func TestOnePromptCheck() {
	_ = strings.Contains("a", "a")
	// _ = strings.Contains("b", "b")
	_ = "strings.Contains("
}

func TestUnrelated() {
	_ = strings.Contains("a", "a")
	_ = strings.Contains("b", "b")
	_ = strings.Contains("c", "c")
}

func helper() {
	_ = strings.Contains("a", "a")
}
GO
cat >>"$ROOT/daemon/internal/prompt/existing_test.go" <<'GO'

func TestUnrelated() {
	_ = strings.Contains("a", "a")
}
GO
run_check
assert_rc 0
assert_not_contains 'notice:'

begin_case "guard 4 fails when a baselined prompt test grows"
run_check --init
assert_rc 0
cat >>"$ROOT/daemon/internal/prompt/existing_test.go" <<'GO'

func TestAddedInstruction() {
	func() {
		_ = strings.Contains("d", "d")
	}()
}
GO
run_check
assert_rc 1
assert_contains 'existing_test.go: 4 strings.Contains( call(s) exceeds baseline 3'

begin_case "guard 4 counts Unicode test names but ignores methods"
run_check --init
assert_rc 0
cat >>"$ROOT/daemon/internal/prompt/existing_test.go" <<'GO'

type suite struct{}

func (suite) TestMethodPrompt() {
	_ = strings.Contains("a", "a")
}
GO
run_check
assert_rc 0
assert_not_contains 'notice:'
cat >>"$ROOT/daemon/internal/prompt/existing_test.go" <<'GO'

func TestÉPrompt() {
	_ = strings.Contains("b", "b")
}
GO
run_check
assert_rc 1
assert_contains 'existing_test.go: 4 strings.Contains( call(s) exceeds baseline 3'

begin_case "a Go test file that does not parse exits 2"
run_check --init
assert_rc 0
cat >"$ROOT/daemon/internal/prompt/broken_test.go" <<'GO'
package prompt

func TestBrokenPrompt( {
GO
run_check
assert_rc 2
assert_contains 'broken_test.go:3'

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
rm "$ROOT/docs/tier-a-paths.md"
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

echo
echo "passed $pass assertion(s), failed $fail"
[ "$fail" -eq 0 ]
