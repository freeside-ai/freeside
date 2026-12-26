#!/usr/bin/env bash
# test-run-repo-guards.sh: fixtures for the always-on pull-request checks.
#
# Runs scripts/run-repo-guards.sh in shallow clones of synthetic
# repositories whose check scripts are stand-ins, with no network, then
# once with the real history checks. It also asserts that pull-request.yml
# runs the checks on every pull request and that `required` waits for them.
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
RUNNER=$SCRIPT_DIR/run-repo-guards.sh
GUARDS='commit-messages migration-history blame-ignore-revs tier-a-paths credential-literals recipe-selectors test-guards'
HISTORY_GUARDS='commit-messages migration-history blame-ignore-revs tier-a-paths'

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
export GIT_AUTHOR_DATE='2026-01-01T00:00:00Z'
export GIT_COMMITTER_DATE='2026-01-01T00:00:00Z'
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GITHUB_STEP_SUMMARY

pass=0
fail=0
case_number=0
CASE=''
OUT=''
SUMMARY=''
RC=0

begin_case() {
  case_number=$((case_number + 1))
  CASE=$(printf '%02d %s' "$case_number" "$1")
  echo "case: $CASE"
}

report_failure() {
  echo "FAIL [$CASE]: $1"
  echo "$OUT"
  fail=$((fail + 1))
}

assert_rc() {
  if [ "$RC" -eq "$1" ]; then pass=$((pass + 1)); else report_failure "expected rc=$1, got rc=$RC"; fi
}

assert_equal() { # <what> <want> <got>
  if [ "$2" = "$3" ]; then pass=$((pass + 1)); else report_failure "$1: want '$2', got '$3'"; fi
}

assert_contains() { # <what> <text> <wanted part>
  if [[ $2 == *"$3"* ]]; then pass=$((pass + 1)); else report_failure "$1 lacks '$3': $2"; fi
}

results() { # <PASS or FAIL>; prints the guards the summary gives that result
  sed -n "s/^- $1: \([a-z-]*\) ([0-9]* s)\$/\1/p" <<<"$SUMMARY" | tr '\n' ' ' | sed 's/ $//'
}

errors() { sed -n 's/^::error::repo guard failed: //p' <<<"$OUT" | tr '\n' ' ' | sed 's/ $//'; }

without() { # <guard>
  tr ' ' '\n' <<<"$GUARDS" | grep -vxF "$1" | tr '\n' ' ' | sed 's/ $//'
}

STAND_IN=$TMP/stand-in.sh
cat >"$STAND_IN" <<'STUB'
#!/usr/bin/env bash
name=$(basename "$0" .sh)
case $name in
  check) name=$2 ;;
  check-*) name=${name#check-} ;;
esac
echo "$name $*" >>"$CALLS"
echo "output of $name"
[ "${KILL_CHECK:-}" != "$name" ] || kill -9 "$PPID"
[ "$name" != tier-a-lookup ] || printf '%s\n' "$TIER_A_LINES"
[ "${FAIL_CHECK:-}" != "$name" ] || exit 1
STUB

mkdir "$TMP/bin"
REAL_GIT=$(command -v git)
export REAL_GIT CALLS=$TMP/calls FETCHES=$TMP/fetches
cat >"$TMP/bin/git" <<'STUB'
#!/usr/bin/env bash
if [ "$1" = fetch ]; then
  echo "$*" >>"$FETCHES"
  if [ -n "${FAIL_FETCH:-}" ]; then
    echo 'injected fetch failure' >&2
    exit 128
  fi
fi
exec "$REAL_GIT" "$@"
STUB
chmod +x "$TMP/bin/git"

ORIGIN=$TMP/origin
git init -q -b main "$ORIGIN"
commit() { git -C "$ORIGIN" add -A && git -C "$ORIGIN" commit -qm "$1"; }
mkdir -p "$ORIGIN/daemon/migrations" "$ORIGIN/scripts"
printf 'SELECT 1;\n' >"$ORIGIN/daemon/migrations/0001_base.sql"
commit Base
LISTED=$(git -C "$ORIGIN" rev-parse HEAD)
printf '# Base\n%s\n' "$LISTED" >"$ORIGIN/.git-blame-ignore-revs"
cp "$RUNNER" "$ORIGIN/scripts/"
for name in check check-commit-messages check-migration-history check-blame-ignore-revs tier-a-lookup; do
  cp "$STAND_IN" "$ORIGIN/scripts/$name.sh"
done
commit Scripts
git -C "$ORIGIN" checkout -qb work
printf 'Branch\n' >"$ORIGIN/branch.txt"
commit Branch
HEAD_SHA=$(git -C "$ORIGIN" rev-parse HEAD)
git -C "$ORIGIN" checkout -q main
printf 'Target\n' >"$ORIGIN/target.txt"
commit Target
BASE_SHA=$(git -C "$ORIGIN" rev-parse HEAD)

LISTED_LINE='daemon/internal/publish/x.go: Tier A: entry internal/publish/ (GitHub publish)'
export TIER_A_LINES="$LISTED_LINE
README.md: no Tier A entry matches; decide the tier by category"

run_guards() { # [NAME=value]...; runs the checks in a fresh shallow clone
  local clone=$TMP/clone-$case_number
  rm -rf "$clone"
  git clone -q --depth=1 "file://$ORIGIN" "$clone"
  if [ -n "${REAL_CHECKS:-}" ]; then
    for name in $REAL_CHECKS; do cp "$SCRIPT_DIR/$name.sh" "$clone/scripts/"; done
  fi
  : >"$CALLS"
  : >"$FETCHES"
  : >"$TMP/summary"
  RC=0
  OUT=$(cd "$clone" && env PATH="$TMP/bin:$PATH" GITHUB_STEP_SUMMARY="$TMP/summary" "$@" \
    bash scripts/run-repo-guards.sh "$BASE_SHA" "$HEAD_SHA" 2>&1) || RC=$?
  SUMMARY=$(cat "$TMP/summary")
}

begin_case 'every check runs and passes after one fetch'
run_guards
assert_rc 0
assert_equal 'passed checks' "$GUARDS" "$(results PASS)"
assert_equal 'failed checks' '' "$(results FAIL)"
assert_equal 'fetches' "fetch --no-tags --unshallow origin $BASE_SHA $HEAD_SHA" "$(cat "$FETCHES")"
assert_equal 'calls' "blame-ignore-revs $HEAD_SHA
commit-messages $BASE_SHA $HEAD_SHA
credential-literals scripts credential-literals
migration-history $BASE_SHA $HEAD_SHA
recipe-selectors scripts recipe-selectors
test-guards scripts test-guards
tier-a-lookup --range $BASE_SHA $HEAD_SHA
tier-a-paths scripts tier-a-paths" "$(LC_ALL=C sort "$CALLS")"
assert_equal 'first line' '::remove-matcher owner=go::' "$(head -n 1 <<<"$OUT")"
for guard in $GUARDS; do
  assert_contains log "$OUT" "::group::$guard
output of $guard"
done
assert_contains summary "$SUMMARY" "\`\`\`text
$LISTED_LINE
Changed paths no entry lists: 1. Decide their tier by category (AGENTS.md, Assurance Tiers, Classification).
\`\`\`"

begin_case 'the Tier A report says when no changed path is listed'
run_guards TIER_A_LINES=''
assert_rc 0
assert_contains summary "$SUMMARY" "No changed path is on the Tier A list.
Changed paths no entry lists: 0."

for guard in $GUARDS; do
  begin_case "a failing $guard is named and the others still report"
  run_guards FAIL_CHECK="$guard"
  assert_rc 1
  assert_equal 'failed checks' "$guard" "$(results FAIL)"
  assert_equal 'passed checks' "$(without "$guard")" "$(results PASS)"
  assert_equal 'annotations' "$guard" "$(errors)"
  assert_contains log "$OUT" "output of $guard"
done

begin_case 'a failing Tier A report fails tier-a-paths'
run_guards FAIL_CHECK=tier-a-lookup
assert_rc 1
assert_equal 'failed checks' tier-a-paths "$(results FAIL)"

begin_case 'a check killed before it records a result fails'
run_guards KILL_CHECK=commit-messages
assert_rc 1
assert_equal 'failed checks' commit-messages "$(results FAIL)"
assert_contains log "$OUT" 'ended without recording a result'

begin_case 'a failed fetch fails the checks that read history'
run_guards FAIL_FETCH=1
assert_rc 1
assert_equal 'failed checks' "$HISTORY_GUARDS" "$(results FAIL)"
assert_equal 'passed checks' 'credential-literals recipe-selectors test-guards' "$(results PASS)"
assert_equal 'annotations' "$HISTORY_GUARDS" "$(errors)"
assert_contains log "$OUT" 'injected fetch failure'
assert_contains log "$OUT" 'history fetch failed'

begin_case 'the fetch gives the real history checks their ancestry'
REAL_CHECKS='check-migration-history check-blame-ignore-revs' run_guards
assert_rc 0
assert_equal 'passed checks' "$GUARDS" "$(results PASS)"
assert_equal 'stand-ins replaced' '' "$(grep -E '^(migration-history|blame-ignore-revs) ' "$CALLS" || true)"

begin_case 'missing or extra arguments are a usage error'
for arguments in '' "$BASE_SHA" "$BASE_SHA $HEAD_SHA extra"; do
  RC=0
  # shellcheck disable=SC2086 # each word is one argument
  OUT=$(bash "$RUNNER" $arguments 2>&1) || RC=$?
  assert_rc 2
  assert_contains output "$OUT" 'usage:'
done

begin_case 'every pull request runs the checks and required waits for them'
RC=0
OUT=$(python3 - "$SCRIPT_DIR/.." 2>&1 <<'PY'
import re
import sys
from pathlib import Path

caller = (Path(sys.argv[1]) / '.github/workflows/pull-request.yml').read_text()
jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)', caller, re.M | re.S))
job = jobs['repo-guards']
assert not re.search(r'^[\s-]*(if|needs|continue-on-error):', job, re.M), job
assert '    runs-on: ubuntu-latest\n' in job
assert re.findall(r'uses: (\S+)', job) == ['actions/checkout@v4', 'actions/setup-go@v5'], job
assert '          go-version-file: daemon/go.mod\n          cache: false\n' in job
assert '          BASE_SHA: ${{ github.event.pull_request.base.sha }}\n' in job
assert '          HEAD_SHA: ${{ github.event.pull_request.head.sha }}\n' in job
assert '        run: bash scripts/run-repo-guards.sh "$BASE_SHA" "$HEAD_SHA"\n' in job
required = jobs['required']
assert '    if: always()\n' in required
assert '      - repo-guards\n' in required
assert '"repo-guards"' in required.split('keys ==')[1].split(']')[0]
assert '.["repo-guards"].result == "success"' in required
PY
) || RC=$?
assert_rc 0

echo
echo "passed $pass assertion(s), failed $fail"
[ "$fail" -eq 0 ]
