#!/usr/bin/env bash
# exit-run-watchdog.sh — notice a stuck exit run while its agent waits.
#
# Usage:
#   exit-run-watchdog.sh check --root <root> [--task <id> --freesided <path>]
#                              [--read-timeout N] [--max-load N]
#                              [--min-free-mb N]
#   exit-run-watchdog.sh watch --root <root> --for <seconds> [--interval N]
#                              [--task <id> --freesided <path>]
#                              [--read-timeout N] [--stall-after N]
#                              [--max-load N] [--min-free-mb N]
#
# The exit-run skill (.claude/skills/exit-run/SKILL.md, When The Run Waits
# On A Person) starts `watch` as a tracked background task once a pass's
# root exists. The task's exit is what wakes the agent, so the polling loop
# stays out of the model's context. `check` runs one pass and exits.
#
# Checks, in order; the first that fails prints one line and exits 1:
#   root_missing       <root> is not a directory, or <root>/daemon/freeside.db
#                      is not a regular file (the #3564 case).
#   host_overloaded    the five-minute load average per CPU is above
#                      --max-load (default 2), or the load can't be read.
#                      Darwin reads `sysctl -n vm.loadavg` and `sysctl -n
#                      hw.ncpu`; Linux reads /proc/loadavg and `getconf
#                      _NPROCESSORS_ONLN`.
#   disk_low           `df -Pk <root>` shows less than --min-free-mb
#                      (default 5120) available, or can't be read.
#   record_unreadable  with --task: `<freesided> inspect task -db
#                      <root>/daemon/freeside.db -task <id>` fails, takes
#                      longer than --read-timeout seconds (default 120; a
#                      deputy whose control socket never answers), or its
#                      JSON lacks a numeric `as_of_revision` or an `items` or
#                      `runs` array (a section that failed to read renders
#                      null).
#   record_stalled     `watch` with --task only: `as_of_revision` hasn't moved
#                      for --stall-after seconds (default 1800) while no
#                      `items[]` entry has `status` "open" and some run's
#                      `conclusion.final` is not true (a null conclusion
#                      counts as not final). An open item means the run waits
#                      on a person, which the skill's blocked notice covers,
#                      so the stall timer restarts each pass one is open. The
#                      state is held in memory and starts over on each `watch`.
#                      `as_of_revision` is the whole store's revision, so a
#                      write for anything else on the root (another task, a
#                      scheduled usage collection) also restarts the timer.
#                      On an exit run's root those are rare next to
#                      --stall-after, and a daemon that stopped writing, such
#                      as a dead deputy, always stalls.
#
# Clean exits (0), one line each:
#   ok load_per_cpu=<x> free_mb=<n>[ revision=<n> open_items=<n>
#      unfinished_runs=<n>]      a clean `check`
#   ended record_final revision=<n>
#                                `watch` with --task: the task has runs, every
#                                run's conclusion is final, and no item is open
#   ok watched=<seconds>         `watch`: --for elapsed with every check clean
#
# Output names only the check and the values it compared; it never prints
# the record or the inspect command's own output.
#
# Limits: `inspect task` goes through the daemon's control socket while a
# daemon runs on the root and takes the daemon lock otherwise
# (daemon/README.md, Read A Task's Record), so a deputy starting on the
# root during a read can find the lock held. Stop a `watch` that has
# --task before starting a deputy on its root. A record that stays still
# while healthy work runs longer than --stall-after wakes the agent falsely;
# the agent reads the record and re-arms. The script raises no alert and
# notifies nobody; the agent does that.
#
# Reads the clock with `date +%s` and waits with `sleep`, so the suite
# (scripts/test-exit-run-watchdog.sh) can stand in for both.
#
# Bash 3.2 compatible (macOS /bin/bash).
#
# Exit codes:
#   0  a clean check, an ended record, or an elapsed --for
#   1  a check failed
#   2  usage error
set -euo pipefail

PROG=exit-run-watchdog

usage() {
  cat >&2 <<EOF
usage: $PROG check --root <root> [--task <id> --freesided <path>]
                   [--read-timeout N] [--max-load N] [--min-free-mb N]
       $PROG watch --root <root> --for <seconds> [--interval N]
                   [--task <id> --freesided <path>] [--read-timeout N]
                   [--stall-after N] [--max-load N] [--min-free-mb N]
EOF
  exit 2
}

die() { # <message>: usage error
  echo "$PROG: $1" >&2
  exit 2
}

fail() { # <check> <values>: a failed check
  echo "failed $1 $2"
  exit 1
}

# No leading zero: Bash arithmetic would read 010 as octal.
is_count() { [[ "$1" =~ ^(0|[1-9][0-9]*)$ ]]; }
is_number() { [[ "$1" =~ ^[0-9]+(\.[0-9]+)?$ ]]; }

# --- arguments ---------------------------------------------------------------

(($# > 0)) || usage
mode=$1
shift
case $mode in
check | watch) ;;
*) usage ;;
esac

root='' task='' freesided='' watch_for='' interval=60 stall_after=1800
read_timeout=120 max_load=2 min_free_mb=5120
while (($# > 0)); do
  (($# >= 2)) || die "$1 needs a value"
  case $1 in
  --root) root=$2 ;;
  --task) task=$2 ;;
  --freesided) freesided=$2 ;;
  --for) watch_for=$2 ;;
  --interval) interval=$2 ;;
  --stall-after) stall_after=$2 ;;
  --read-timeout) read_timeout=$2 ;;
  --max-load) max_load=$2 ;;
  --min-free-mb) min_free_mb=$2 ;;
  *) die "unknown flag $1" ;;
  esac
  shift 2
done

[[ -n "$root" ]] || die "--root is required"
[[ -z "$task" || -n "$freesided" ]] || die "--task needs --freesided"
[[ -z "$freesided" || -n "$task" ]] || die "--freesided needs --task"
is_number "$max_load" || die "--max-load takes a non-negative number"
is_count "$min_free_mb" || die "--min-free-mb takes a whole number"
if ! is_count "$read_timeout" || ((read_timeout == 0)); then
  die "--read-timeout takes whole seconds above 0"
fi
if [[ $mode == watch ]]; then
  [[ -n "$watch_for" ]] || die "watch needs --for"
  is_count "$watch_for" || die "--for takes whole seconds"
  if ! is_count "$interval" || ((interval == 0)); then
    die "--interval takes whole seconds above 0"
  fi
  is_count "$stall_after" || die "--stall-after takes whole seconds"
else
  [[ -z "$watch_for" ]] || die "--for applies to watch only"
fi

db=$root/daemon/freeside.db

# The record read's output lands here, never on stdout.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

# --- checks ------------------------------------------------------------------

check_root() {
  [[ -d "$root" && -f "$db" ]] || fail root_missing "root=$root"
}

# check_host: sets load_per_cpu.
check_host() {
  local loadavg ncpu five
  case $(uname -s) in
  Darwin)
    if ! loadavg=$(sysctl -n vm.loadavg 2>/dev/null) ||
      ! ncpu=$(sysctl -n hw.ncpu 2>/dev/null); then
      fail host_overloaded "unreadable source=sysctl"
    fi
    five=$(printf '%s\n' "$loadavg" | awk '{ gsub(/[{}]/, ""); print $2 }')
    ;;
  Linux)
    if ! five=$(awk '{ print $2 }' /proc/loadavg 2>/dev/null) ||
      ! ncpu=$(getconf _NPROCESSORS_ONLN 2>/dev/null); then
      fail host_overloaded "unreadable source=proc"
    fi
    ;;
  *) die "the load check supports Darwin and Linux only" ;;
  esac
  if ! is_number "$five" || ! is_count "$ncpu" || ((ncpu == 0)); then
    fail host_overloaded "unreadable load=$five ncpu=$ncpu"
  fi
  load_per_cpu=$(awk -v l="$five" -v n="$ncpu" 'BEGIN { printf "%.2f", l / n }')
  if awk -v x="$load_per_cpu" -v m="$max_load" 'BEGIN { exit !(x > m) }'; then
    fail host_overloaded "load_per_cpu=$load_per_cpu max=$max_load"
  fi
}

# check_disk: sets free_mb.
check_disk() {
  local avail_kb
  avail_kb=$(df -Pk "$root" 2>/dev/null | tail -n 1 | awk '{ print $4 }') ||
    fail disk_low "unreadable source=df"
  is_count "$avail_kb" || fail disk_low "unreadable available=$avail_kb"
  free_mb=$((avail_kb / 1024))
  ((free_mb >= min_free_mb)) || fail disk_low "free_mb=$free_mb min=$min_free_mb"
}

# read_record: runs the record read under --read-timeout into
# $scratch/record. It polls with /bin/sleep by path, so the deadline is wall
# time even under the suite's sleep stand-in. (`command -p sleep` would hash
# `sleep` to the system binary for the watch loop too.)
read_record() {
  local pid rc ticks=0
  "$freesided" inspect task -db "$db" -task "$task" >"$scratch/record" 2>/dev/null &
  pid=$!
  while kill -0 "$pid" 2>/dev/null; do
    if ((ticks >= read_timeout * 10)); then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      fail record_unreadable "task=$task timed_out_after=$read_timeout"
    fi
    /bin/sleep 0.1
    ticks=$((ticks + 1))
  done
  set +e
  wait "$pid"
  rc=$?
  set -e
  ((rc == 0)) || fail record_unreadable "task=$task exit=$rc"
}

# check_record: sets revision, open_items, unfinished_runs, and runs.
check_record() {
  local fields
  read_record
  if ! fields=$(jq -er <"$scratch/record" '
      select((.as_of_revision | type) == "number"
        and (.items | type) == "array" and (.runs | type) == "array")
      | [.as_of_revision,
         ([.items[] | select(.status == "open")] | length),
         ([.runs[] | select((.conclusion.final // false) != true)] | length),
         (.runs | length)]
      | @tsv' 2>/dev/null); then
    fail record_unreadable "task=$task parse=failed"
  fi
  # @tsv separates with tabs; read splits on them as whitespace.
  read -r revision open_items unfinished_runs runs <<<"$fields"
}

pass() { # one pass of every check that applies
  check_root
  check_host
  check_disk
  [[ -z "$task" ]] || check_record
}

# --- check -------------------------------------------------------------------

if [[ $mode == check ]]; then
  pass
  line="ok load_per_cpu=$load_per_cpu free_mb=$free_mb"
  [[ -z "$task" ]] ||
    line="$line revision=$revision open_items=$open_items unfinished_runs=$unfinished_runs"
  echo "$line"
  exit 0
fi

# --- watch -------------------------------------------------------------------

start=$(date +%s)
last_revision='' last_change=$start
while :; do
  pass
  now=$(date +%s)
  if [[ -n "$task" ]]; then
    if ((runs > 0 && unfinished_runs == 0 && open_items == 0)); then
      echo "ended record_final revision=$revision"
      exit 0
    fi
    if [[ "$revision" != "$last_revision" ]] || ((open_items > 0 || unfinished_runs == 0)); then
      last_revision=$revision
      last_change=$now
    elif ((now - last_change >= stall_after)); then
      fail record_stalled "revision=$revision unchanged_for=$((now - last_change)) stall_after=$stall_after"
    fi
  fi
  elapsed=$((now - start))
  if ((elapsed >= watch_for)); then
    echo "ok watched=$elapsed"
    exit 0
  fi
  remaining=$((watch_for - elapsed))
  sleep $((remaining < interval ? remaining : interval))
done
