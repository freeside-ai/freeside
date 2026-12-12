#!/usr/bin/env bash
# test-merge-result-audit-terminal.sh — runs the merge-result audit
# suite's file-deleting cases with a terminal on their stdin, under a
# deadline.
#
# CI runs suites without a terminal, so a command that prompts only when
# stdin is a terminal never shows there. Case 13 of the audit suite once
# deleted a loose object, which git writes read-only, with a bare `rm`;
# on a terminal `rm` asked to override the mode and the suite waited
# forever (#3734). This suite gives those cases a pseudo-terminal it
# never writes to, so any such prompt stalls the run until the deadline,
# then kills the run's process group and fails.
#
# It runs only the cases whose body runs `rm`, the command class behind
# #3734, so the audit suite's full pass runs once, in its own suite. It
# finds them by reading test-merge-result-audit.sh, so a new case that
# deletes a file joins this run without a list to update, and it passes
# them to that suite as MERGE_RESULT_AUDIT_CASES. A scan that finds no
# such case fails, so a change to the audit suite's layout can't turn
# this suite into a silent pass.
#
# Exit code: 0 when the selected cases exit 0 before the deadline, 1
# otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
SUITE=$SCRIPT_DIR/test-merge-result-audit.sh
DEADLINE_SECONDS=180

pass=0
fail=0

DELETING_CASES=()
while IFS= read -r name; do DELETING_CASES+=("$name"); done < <(awk '
  /^case_[0-9][0-9]\(\) \{$/ { name = substr($0, 6, 2); next }
  /^\}$/ { name = ""; next }
  name != "" && !/^[[:space:]]*#/ && /(^|[[:space:]])rm[[:space:]]/ && !(name in seen) {
    seen[name] = 1
    print name
  }
' "$SUITE")
if [ "${#DELETING_CASES[@]}" -eq 0 ]; then
  echo "FAIL [scan]: no case_NN function in $SUITE runs rm"
  exit 1
fi
CASES="${DELETING_CASES[*]}"

echo "case: audit cases that delete files ($CASES) on a terminal finish"
set +e
OUT=$(python3 -I - "$SUITE" "$DEADLINE_SECONDS" "$CASES" 2>&1 <<'PY'
import os
import signal
import subprocess
import sys

suite, deadline, cases = sys.argv[1], int(sys.argv[2]), sys.argv[3]

# The child's stdin is the pty's slave end; nothing ever writes to the
# master, so a prompt waits until the deadline. Output goes to a pipe so
# the tail can be shown on failure.
master, slave = os.openpty()
proc = subprocess.Popen(
    ["bash", suite],
    stdin=slave,
    stdout=subprocess.PIPE,
    stderr=subprocess.STDOUT,
    start_new_session=True,
    env={**os.environ, "MERGE_RESULT_AUDIT_CASES": cases},
)
os.close(slave)

timed_out = False
try:
    out, _ = proc.communicate(timeout=deadline)
except subprocess.TimeoutExpired:
    timed_out = True
    # The new session made the child a process-group leader, so this
    # reaches the waiting command too; the suite's EXIT trap then removes
    # its temp directory.
    os.killpg(proc.pid, signal.SIGTERM)
    try:
        out, _ = proc.communicate(timeout=30)
    except subprocess.TimeoutExpired:
        os.killpg(proc.pid, signal.SIGKILL)
        out, _ = proc.communicate()
os.close(master)

if timed_out:
    print(f"timed out after {deadline}s, output tail:")
elif proc.returncode != 0:
    print(f"exited {proc.returncode}, output tail:")
else:
    sys.exit(0)
for line in out.decode(errors="replace").splitlines()[-20:]:
    print(f"    | {line}")
sys.exit(1)
PY
)
RC=$?
set -e

if [ "$RC" -eq 0 ]; then
  pass=$((pass + 1))
else
  fail=$((fail + 1))
  echo "FAIL [audit cases that delete files on a terminal finish]: rc=$RC"
  printf '%s\n' "$OUT"
fi

echo
echo "passed $pass assertion(s), failed $fail"
if [ "$fail" -gt 0 ]; then
  exit 1
fi
