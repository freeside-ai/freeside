#!/usr/bin/env bash
# test-merge-result-audit-terminal.sh — runs test-merge-result-audit.sh
# with a terminal on its stdin, under a deadline.
#
# CI runs suites without a terminal, so a command that prompts only when
# stdin is a terminal never shows there. Case 13 of the audit suite once
# deleted a loose object, which git writes read-only, with a bare `rm`;
# on a terminal `rm` asked to override the mode and the suite waited
# forever (#3734). This suite gives the audit suite a pseudo-terminal it
# never writes to, so any such prompt stalls the run until the deadline,
# then kills the run's process group and fails.
#
# Exit code: 0 when the audit suite exits 0 before the deadline, 1
# otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
SUITE=$SCRIPT_DIR/test-merge-result-audit.sh
# The audit suite takes about 8 seconds; the margin covers a slow runner.
DEADLINE_SECONDS=180

pass=0
fail=0

echo "case: audit suite on a terminal finishes"
set +e
OUT=$(python3 -I - "$SUITE" "$DEADLINE_SECONDS" 2>&1 <<'PY'
import os
import signal
import subprocess
import sys

suite, deadline = sys.argv[1], int(sys.argv[2])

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
  echo "FAIL [audit suite on a terminal finishes]: rc=$RC"
  printf '%s\n' "$OUT"
fi

echo
echo "passed $pass assertion(s), failed $fail"
if [ "$fail" -gt 0 ]; then
  exit 1
fi
