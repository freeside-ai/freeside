#!/usr/bin/env bash
# test-exit-run-watchdog.sh — regression suite for exit-run-watchdog.sh.
#
# Runs the watchdog with stand-ins for freesided, uname, sysctl, getconf,
# df, the clock (`date +%s`), and sleep first on PATH, so it reads no real
# daemon, host, or disk. The sleep stand-in advances the clock instead of
# waiting, so a `watch` runs in no wall time. The freesided stand-in answers
# `inspect task` with the next line of a records file, staying on the last,
# fails or hangs while a marker file exists. The suite checks each check passing
# and failing, the stall firing, the stall held off by an open item and by
# all-final runs, a moving revision resetting the stall timer, a failed or
# hung inspect read, a failed load or disk probe, --for expiry, usage errors, that output never carries the
# record's other fields, and that the script is executable.
# The watchdog runs under /bin/bash, which is Bash 3.2 on macOS.
#
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT=$(cd "$(dirname "$0")" && pwd)/exit-run-watchdog.sh

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

pass=0
fail=0

BIN=$TMP/bin
mkdir -p "$BIN"
export STANDIN=$TMP/standin

cat >"$BIN/freesided" <<'EOF'
#!/usr/bin/env bash
# freesided stand-in: `inspect task` prints the next line of records.
printf '%s\n' "$*" >>"$STANDIN/freesided-args"
[[ ! -e "$STANDIN/inspect-fail" ]] || exit 3
[[ ! -e "$STANDIN/inspect-hang" ]] || exec /bin/sleep 30
n=$(($(cat "$STANDIN/calls") + 1))
echo "$n" >"$STANDIN/calls"
total=$(wc -l <"$STANDIN/records" | tr -d ' ')
((n <= total)) || n=$total
sed -n "${n}p" "$STANDIN/records"
EOF
cat >"$BIN/uname" <<'EOF'
#!/usr/bin/env bash
cat "$STANDIN/uname"
EOF
cat >"$BIN/sysctl" <<'EOF'
#!/usr/bin/env bash
[[ ! -e "$STANDIN/sysctl-fail" ]] || exit 2
case $2 in
vm.loadavg) printf '{ 0.50 %s 0.40 }\n' "$(cat "$STANDIN/load")" ;;
hw.ncpu) cat "$STANDIN/ncpu" ;;
*) exit 1 ;;
esac
EOF
cat >"$BIN/getconf" <<'EOF'
#!/usr/bin/env bash
cat "$STANDIN/ncpu"
EOF
cat >"$BIN/df" <<'EOF'
#!/usr/bin/env bash
[[ ! -e "$STANDIN/df-fail" ]] || exit 1
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
echo "/dev/disk3s5 994662584 1000 $(cat "$STANDIN/avail-kb") 40% /System/Volumes/Data"
EOF
cat >"$BIN/date" <<'EOF'
#!/usr/bin/env bash
if [[ "$*" == +%s ]]; then cat "$STANDIN/now"; else exec /bin/date "$@"; fi
EOF
cat >"$BIN/sleep" <<'EOF'
#!/usr/bin/env bash
# sleep stand-in: advances the clock; removes the root named in
# remove-on-sleep once, to fail a check mid-watch.
echo $(($(cat "$STANDIN/now") + $1)) >"$STANDIN/now"
if [[ -s "$STANDIN/remove-on-sleep" ]]; then
  rm -rf "$(cat "$STANDIN/remove-on-sleep")"
  rm -f "$STANDIN/remove-on-sleep"
fi
EOF
chmod +x "$BIN"/*

ROOT=$TMP/root

# reset: a valid root, a quiet host with room on disk, and no records.
reset() {
  rm -rf "$STANDIN" "$ROOT"
  mkdir -p "$STANDIN" "$ROOT/daemon"
  : >"$ROOT/daemon/freeside.db"
  echo Darwin >"$STANDIN/uname"
  echo 1.00 >"$STANDIN/load"
  echo 4 >"$STANDIN/ncpu"
  echo $((10240 * 1024)) >"$STANDIN/avail-kb"
  echo 1000000 >"$STANDIN/now"
  echo 0 >"$STANDIN/calls"
  : >"$STANDIN/records"
  : >"$STANDIN/freesided-args"
}

# record <revision> <item status|-> <run final...>: appends one record line.
# A run final of null writes a null conclusion. Each record carries a
# marker field the output must never show.
record() {
  local revision=$1 item=$2 items runs='' final
  shift 2
  if [[ $item == - ]]; then items='[]'; else items="[{\"status\":\"$item\",\"title\":\"SECRETTITLE\"}]"; fi
  for final in "$@"; do
    [[ -z "$runs" ]] || runs="$runs,"
    if [[ $final == null ]]; then
      runs="$runs{\"run_id\":\"r\",\"conclusion\":null}"
    else
      runs="$runs{\"run_id\":\"r\",\"conclusion\":{\"final\":$final}}"
    fi
  done
  printf '{"version":"freeside-task-record-v24","as_of_revision":%s,"task":{"secret":"SECRETBODY"},"items":%s,"runs":[%s]}\n' \
    "$revision" "$items" "$runs" >>"$STANDIN/records"
}

# watchdog <args...>: runs the watchdog; sets RC and OUT, and keeps every
# output for the leak check.
watchdog() {
  set +e
  OUT=$(PATH="$BIN:$PATH" /bin/bash "$SCRIPT" "$@" 2>&1)
  RC=$?
  set -e
  printf '%s\n' "$OUT" >>"$TMP/all-output"
}

TASK=(--task task-1 --freesided "$BIN/freesided")

expect() { # <description> <condition...>
  local description=$1
  shift
  if "$@"; then
    pass=$((pass + 1))
  else
    fail=$((fail + 1))
    echo "FAIL: $description (rc=$RC)"
    printf '%s\n' "$OUT" | sed 's/^/    | /'
  fi
}

eq() { [[ "$1" == "$2" ]]; }
has() { [[ "$1" == *"$2"* ]]; }

echo "case: a clean check"
reset
watchdog check --root "$ROOT"
expect "exits 0" eq "$RC" 0
expect "prints the values it read" eq "$OUT" "ok load_per_cpu=0.25 free_mb=10240"

echo "case: a clean check with the record"
reset
record 7 open false
watchdog check --root "$ROOT" "${TASK[@]}"
expect "exits 0" eq "$RC" 0
expect "adds the record's counts" eq "$OUT" "ok load_per_cpu=0.25 free_mb=10240 revision=7 open_items=1 unfinished_runs=1"
expect "reads the root's database for the task" eq "$(cat "$STANDIN/freesided-args")" "inspect task -db $ROOT/daemon/freeside.db -task task-1"

echo "case: root_missing"
reset
rm -f "$ROOT/daemon/freeside.db"
watchdog check --root "$ROOT"
expect "a missing database fails" eq "$RC" 1
expect "it names the check and the root" eq "$OUT" "failed root_missing root=$ROOT"
rm -rf "$ROOT"
watchdog check --root "$ROOT"
expect "a deleted root fails" eq "$RC" 1
expect "it names the check" has "$OUT" "failed root_missing"
reset
rm -f "$ROOT/daemon/freeside.db"
mkdir "$ROOT/daemon/freeside.db"
watchdog check --root "$ROOT"
expect "a directory in the database's place fails" eq "$RC" 1

echo "case: host_overloaded"
reset
echo 8.04 >"$STANDIN/load"
watchdog check --root "$ROOT"
expect "a load above the limit fails" eq "$RC" 1
expect "it names the values" eq "$OUT" "failed host_overloaded load_per_cpu=2.01 max=2"
watchdog check --root "$ROOT" --max-load 2.5
expect "a raised limit passes" eq "$RC" 0
echo 8.00 >"$STANDIN/load"
watchdog check --root "$ROOT"
expect "a load at the limit passes" eq "$RC" 0
echo 0 >"$STANDIN/ncpu"
watchdog check --root "$ROOT"
expect "an unreadable CPU count fails" eq "$RC" 1
expect "it says the load was unreadable" has "$OUT" "failed host_overloaded unreadable"
touch "$STANDIN/sysctl-fail"
watchdog check --root "$ROOT"
expect "a failed sysctl fails the check" eq "$RC" 1
expect "with one line naming it" eq "$OUT" "failed host_overloaded unreadable source=sysctl"

echo "case: the Linux load source"
reset
echo Linux >"$STANDIN/uname"
echo 1 >"$STANDIN/ncpu"
if [[ -r /proc/loadavg ]]; then
  watchdog check --root "$ROOT" --max-load 100000
  expect "reads /proc/loadavg and getconf" has "$OUT" "ok load_per_cpu="
else
  echo "  (skipped: no /proc/loadavg on this host)"
fi
echo FreeBSD >"$STANDIN/uname"
watchdog check --root "$ROOT"
expect "another host is refused" eq "$RC" 2

echo "case: disk_low"
reset
echo $((4096 * 1024)) >"$STANDIN/avail-kb"
watchdog check --root "$ROOT"
expect "too little free space fails" eq "$RC" 1
expect "it names the values" eq "$OUT" "failed disk_low free_mb=4096 min=5120"
watchdog check --root "$ROOT" --min-free-mb 4096
expect "a lowered minimum passes" eq "$RC" 0
touch "$STANDIN/df-fail"
watchdog check --root "$ROOT"
expect "a failed df fails the check" eq "$RC" 1
expect "with one line naming it" eq "$OUT" "failed disk_low unreadable source=df"

echo "case: record_unreadable"
reset
record 7 - false
touch "$STANDIN/inspect-fail"
watchdog check --root "$ROOT" "${TASK[@]}"
expect "a failed inspect read fails" eq "$RC" 1
expect "it names the task and exit status" eq "$OUT" "failed record_unreadable task=task-1 exit=3"
rm -f "$STANDIN/inspect-fail"
echo 'not json' >"$STANDIN/records"
watchdog check --root "$ROOT" "${TASK[@]}"
expect "output that isn't JSON fails" eq "$RC" 1
expect "it says the parse failed" eq "$OUT" "failed record_unreadable task=task-1 parse=failed"
echo '{"as_of_revision":7,"items":null,"items_error":{"kind":"x"},"runs":[]}' >"$STANDIN/records"
echo 0 >"$STANDIN/calls"
watchdog check --root "$ROOT" "${TASK[@]}"
expect "a section that failed to read fails" eq "$RC" 1
record 7 - false
touch "$STANDIN/inspect-hang"
watchdog check --root "$ROOT" "${TASK[@]}" --read-timeout 1
expect "a read that never answers fails" eq "$RC" 1
expect "it names the deadline" eq "$OUT" "failed record_unreadable task=task-1 timed_out_after=1"

echo "case: the stall fires"
reset
record 7 - true false
watchdog watch --root "$ROOT" "${TASK[@]}" --for 6000 --interval 60 --stall-after 600
expect "an unmoving record with a live run fails" eq "$RC" 1
expect "it names the revision and the wait" eq "$OUT" "failed record_stalled revision=7 unchanged_for=600 stall_after=600"
expect "it fired after the stall time" eq "$(cat "$STANDIN/now")" 1000600

echo "case: a null conclusion counts as not final"
reset
record 7 - null
watchdog watch --root "$ROOT" "${TASK[@]}" --for 6000 --stall-after 600
expect "it stalls" has "$OUT" "failed record_stalled"

echo "case: a moving revision resets the stall timer"
reset
for revision in 1 1 1 1 1 1 1 1 2 2 2 2 2 2 2 2 2 2 2 2; do record "$revision" - false; done
watchdog watch --root "$ROOT" "${TASK[@]}" --for 6000 --interval 60 --stall-after 600
expect "it stalls only after the second revision's wait" eq "$OUT" "failed record_stalled revision=2 unchanged_for=600 stall_after=600"
expect "the timer restarted at the move" eq "$(cat "$STANDIN/now")" $((1000000 + 8 * 60 + 600))

echo "case: an open item holds off the stall"
reset
record 7 open false
watchdog watch --root "$ROOT" "${TASK[@]}" --for 900 --interval 60 --stall-after 300
expect "it watches to the end" eq "$RC" 0
expect "and says --for elapsed" eq "$OUT" "ok watched=900"

echo "case: the timer restarts when the item closes"
reset
for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do record 7 open false; done
record 7 resolved false
watchdog watch --root "$ROOT" "${TASK[@]}" --for 6000 --interval 60 --stall-after 600
expect "it stalls a stall time after the close" eq "$OUT" "failed record_stalled revision=7 unchanged_for=600 stall_after=600"
expect "counted from the last open pass" eq "$(cat "$STANDIN/now")" $((1000000 + 14 * 60 + 600))

echo "case: all-final runs end the watch"
reset
record 7 - false
record 8 - true true
watchdog watch --root "$ROOT" "${TASK[@]}" --for 6000 --stall-after 600
expect "exits 0" eq "$RC" 0
expect "says the record ended" eq "$OUT" "ended record_final revision=8"

echo "case: all-final runs with an open item keep watching"
reset
record 7 open true
watchdog watch --root "$ROOT" "${TASK[@]}" --for 600 --stall-after 60
expect "it neither ends nor stalls" eq "$OUT" "ok watched=600"

echo "case: a task with no runs yet neither ends nor stalls"
reset
record 3 -
watchdog watch --root "$ROOT" "${TASK[@]}" --for 600 --stall-after 60
expect "it watches to the end" eq "$OUT" "ok watched=600"

echo "case: --for expiry"
reset
watchdog watch --root "$ROOT" --for 150 --interval 60
expect "exits 0" eq "$RC" 0
expect "says how long it watched" eq "$OUT" "ok watched=150"
expect "the last sleep stopped at --for" eq "$(cat "$STANDIN/now")" 1000150

echo "case: a check failing mid-watch"
reset
echo "$ROOT" >"$STANDIN/remove-on-sleep"
watchdog watch --root "$ROOT" --for 6000 --interval 60
expect "exits 1" eq "$RC" 1
expect "names the check" eq "$OUT" "failed root_missing root=$ROOT"
expect "on the pass after the root went" eq "$(cat "$STANDIN/now")" 1000060

echo "case: usage errors"
reset
for args in "" "status --root $ROOT" "check" "watch --root $ROOT" \
  "check --root $ROOT --for 60" "check --root $ROOT --task task-1" \
  "check --root $ROOT --freesided $BIN/freesided" \
  "check --root $ROOT --max-load high" "check --root $ROOT --min-free-mb 1.5" \
  "check --root $ROOT --min-free-mb 08" "watch --root $ROOT --for 010" \
  "check --root $ROOT --read-timeout 0" \
  "watch --root $ROOT --for soon" "watch --root $ROOT --for 60 --interval 0" \
  "watch --root $ROOT --for 60 --stall-after -1" "check --root $ROOT --bogus 1" \
  "check --root"; do
  # shellcheck disable=SC2086 # each case is a word list
  watchdog $args
  expect "'$args' is a usage error" eq "$RC" 2
done

echo "case: output carries no record contents"
no_leak() { ! grep -q -e SECRETBODY -e SECRETTITLE "$TMP/all-output"; }
expect "no task body or item title appears" no_leak

echo "case: the watchdog is executable, as the skill runs it"
expect "the script carries the executable bit" test -x "$SCRIPT"

echo
echo "passed $pass assertion(s), failed $fail"
if [ "$fail" -gt 0 ]; then
  exit 1
fi
