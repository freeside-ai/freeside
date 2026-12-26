#!/usr/bin/env bash
# run-repo-guards.sh: run the checks every pull request gets, in one job.
#
# Usage: bash scripts/run-repo-guards.sh <base-sha> <head-sha>
#
# The repo-guards job in .github/workflows/pull-request.yml runs this on
# every pull request, and `required` waits for it. One job holds all seven
# checks so a pull request takes one runner and fetches its history once:
#
#   commit-messages      each commit's message (check-commit-messages.sh)
#   migration-history    no merged migration removed
#                        (check-migration-history.sh)
#   blame-ignore-revs    each listed commit is in the head's history
#                        (check-blame-ignore-revs.sh)
#   tier-a-paths         each Tier A path resolves (check-tier-a-paths.sh);
#                        it also reports which changed paths the list names
#                        (tier-a-lookup.sh), and a tier never fails it
#   credential-literals  no tracked file holds credential-shaped text
#                        (check-credential-literals.sh)
#   recipe-selectors     the verification recipe's paths match CI's
#                        selectors (check-recipe-selectors.py)
#   test-guards          the test-growth limits (check-test-guards.py)
#
# The checks run at the same time. Those that read history start once the
# fetch from `origin` succeeds; if it fails, they are reported as failed.
# A failed check never stops the others. For each check the log holds its
# output in a group, then a PASS or FAIL line with its elapsed seconds, and
# an error annotation names each failure. When GITHUB_STEP_SUMMARY is set,
# the results and the Tier A report are appended to that file.
#
# actions/setup-go registers a problem matcher that turns any log line like
# `x.go: text` into an error annotation, which the Tier A report's lines
# match, so the first line of output removes it.
#
# The fetch writes only under .git. Run it from a disposable checkout: in a
# shallow one, the fetch makes the history complete.
#
# Exit codes:
#   0  every check passed
#   1  a check failed or did not run
#   2  usage error
set -euo pipefail

PROG=run-repo-guards

if [ "$#" -ne 2 ] || [ -z "$1" ] || [ -z "$2" ]; then
  echo "usage: $PROG <base-sha> <head-sha>" >&2
  exit 2
fi
BASE_SHA=$1
HEAD_SHA=$2
SUMMARY=${GITHUB_STEP_SUMMARY:-/dev/null}

cd "$(dirname "$0")/.."
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

GUARDS=(commit-messages migration-history blame-ignore-revs tier-a-paths
  credential-literals recipe-selectors test-guards)

echo "::remove-matcher owner=go::"

part_guards=()
part_pids=()

start() { # <guard> <command>...
  local guard=$1 part=${#part_pids[@]}
  shift
  (
    SECONDS=0
    trap 'echo "$SECONDS" >"$WORK/$part.seconds"' EXIT
    "$@"
  ) >"$WORK/$part.log" 2>&1 &
  part_guards+=("$guard")
  part_pids+=("$!")
}

fetch_history() {
  if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
    git fetch --no-tags --unshallow origin "$BASE_SHA" "$HEAD_SHA"
  else
    git fetch --no-tags origin "$BASE_SHA" "$HEAD_SHA"
  fi
}

# shellcheck disable=SC2329 # invoked through start
history_fetch_failed() {
  echo "history fetch failed"
  return 1
}

# shellcheck disable=SC2329 # invoked through start
report_tier_a_paths() {
  local report listed unlisted
  report=$(bash scripts/tier-a-lookup.sh --range "$BASE_SHA" "$HEAD_SHA")
  printf '%s\n' "$report"
  listed=$(grep -E ': (Tier A: entry|not Tier A by path: test-only file|the Tier A list itself;)' <<<"$report" || [ "$?" -eq 1 ])
  unlisted=$(grep -c ': no Tier A entry matches;' <<<"$report" || [ "$?" -eq 1 ])
  {
    echo '```text'
    printf '%s\n' "${listed:-No changed path is on the Tier A list.}"
    echo "Changed paths no entry lists: $unlisted. Decide their tier by category (AGENTS.md, Assurance Tiers, Classification)."
    echo '```'
  } >"$WORK/tier-a-report.md"
}

for guard in tier-a-paths credential-literals recipe-selectors test-guards; do
  start "$guard" bash scripts/check.sh scripts "$guard"
done

SECONDS=0
history=PASS
fetch_history >"$WORK/fetch.log" 2>&1 || history=FAIL
echo "::group::history fetch"
cat "$WORK/fetch.log"
echo "::endgroup::"
echo "$history: history fetch ($SECONDS s)"

if [ "$history" = PASS ]; then
  start commit-messages bash scripts/check-commit-messages.sh "$BASE_SHA" "$HEAD_SHA"
  start migration-history bash scripts/check-migration-history.sh "$BASE_SHA" "$HEAD_SHA"
  start blame-ignore-revs bash scripts/check-blame-ignore-revs.sh "$HEAD_SHA"
  start tier-a-paths report_tier_a_paths
else
  for guard in commit-messages migration-history blame-ignore-revs tier-a-paths; do
    start "$guard" history_fetch_failed
  done
fi

failed=0
for guard in "${GUARDS[@]}"; do
  result=''
  elapsed=0
  echo "::group::$guard"
  for part in "${!part_pids[@]}"; do
    [ "${part_guards[$part]}" = "$guard" ] || continue
    status=0
    wait "${part_pids[$part]}" || status=$?
    cat "$WORK/$part.log"
    if [ "$status" -ne 0 ]; then
      echo "exit $status"
      result=FAIL
    fi
    if [ -s "$WORK/$part.seconds" ]; then
      elapsed=$((elapsed + $(cat "$WORK/$part.seconds")))
    else
      echo "ended without recording a result"
      result=FAIL
    fi
    result=${result:-PASS}
  done
  echo "::endgroup::"
  result=${result:-FAIL}
  echo "$result: $guard ($elapsed s)"
  echo "- $result: $guard ($elapsed s)" >>"$WORK/summary.md"
  if [ "$result" = FAIL ]; then
    failed=1
    echo "::error::repo guard failed: $guard"
  fi
done

{
  cat "$WORK/summary.md"
  if [ -f "$WORK/tier-a-report.md" ]; then
    echo
    cat "$WORK/tier-a-report.md"
  fi
} >>"$SUMMARY"

exit "$failed"
