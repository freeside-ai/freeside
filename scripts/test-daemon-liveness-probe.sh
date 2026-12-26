#!/usr/bin/env bash
# test-daemon-liveness-probe.sh — regression suite for daemon-liveness-probe.sh.
#
# Runs the probe under a synthetic HOME with stand-ins for curl, launchctl,
# sleep, freesided, and the clock (`date +%s`), so it uses no network, asks no
# real daemon, and never touches a real LaunchAgent. The curl stand-in answers
# health polls from a control file, records every ntfy send, and logs every
# argument list it receives. The launchctl stand-in keeps one marker per
# loaded label, and `tick` runs each loaded job from its installed plist, as
# launchd would. The suite covers the unreachable and crash-loop alarms; the
# execution, startup, update, review, and coverage alarms behind a health
# check that stays good; the two jobs watching each other; unusable state; delivery, retry, and
# recovery; config and state refusal; secrecy of the topic, the token, and
# what freesided prints; and install, upgrade, partial failure, and uninstall.
# The probe runs under /bin/bash, which is Bash 3.2 on macOS, as the
# LaunchAgents run it.
#
# The cases run in groups, up to FREESIDE_SUITE_WORKERS groups at once (default:
# the core count, at most 4; 1 runs them one after another). A group is a
# function whose cases may share state; no case depends on another group's. Each
# group has its own HOME, stand-in state, and output record, and scans them for
# secrets before it ends. Its output prints whole, in source order, followed by
# the seconds it took, and a group that ends before it reports its counts fails
# the suite. CASE_GROUP_SECONDS lists every group with its rough time, which
# orders the groups, longest first.
#
# Exit code: 0 when every assertion passes, 1 otherwise, 2 for a malformed
# FREESIDE_SUITE_WORKERS.
set -euo pipefail

SCRIPT=$(cd "$(dirname "$0")" && pwd)/daemon-liveness-probe.sh

cores=$(getconf _NPROCESSORS_ONLN 2>/dev/null) || cores=1
workers=${FREESIDE_SUITE_WORKERS-$((cores < 4 ? cores : 4))}
if [[ ! $workers =~ ^[1-9][0-9]{0,2}$ ]]; then
  echo "FREESIDE_SUITE_WORKERS must be a whole number from 1 to 999, got '$workers'" >&2
  exit 2
fi

TMP=$(mktemp -d)
lane_pids=()
stop_lanes() {
  local pid tries=0
  [[ ${#lane_pids[@]} -gt 0 ]] || return 0
  for pid in "${lane_pids[@]}"; do kill -TERM -- "-$pid" 2>/dev/null || :; done
  for pid in "${lane_pids[@]}"; do
    while kill -0 -- "-$pid" 2>/dev/null; do
      if [[ $((tries += 1)) -gt 50 ]]; then
        kill -KILL -- "-$pid" 2>/dev/null || :
        break
      fi
      sleep 0.1
    done
  done
}
trap 'stop_lanes; rm -rf "$TMP"' EXIT

pass=0
fail=0

TOPIC_URL=https://ntfy.example/SECRETTOPIC0123456789
TOKEN=tk_SECRETTOKEN0123456789
BIN=$TMP/bin
mkdir -p "$BIN"

cat >"$BIN/curl" <<'EOF'
#!/usr/bin/env bash
# curl stand-in: a call with --config is an ntfy send, any other a health poll.
printf '%s\n' "$*" >>"$STANDIN/curl-args"
output='' message='' send=0
while (($# > 0)); do
  case $1 in
  --output) output=$2; shift ;;
  --data-binary) message=$2; shift ;;
  --config) send=1; shift ;;
  esac
  shift
done
if ((send)); then
  cat >>"$STANDIN/curl-config"
  code=$(cat "$STANDIN/ntfy-code")
  if [[ -s "$STANDIN/ntfy-queue" ]]; then
    code=$(head -n 1 "$STANDIN/ntfy-queue")
    tail -n +2 "$STANDIN/ntfy-queue" >"$STANDIN/ntfy-queue.next"
    mv "$STANDIN/ntfy-queue.next" "$STANDIN/ntfy-queue"
  fi
  [[ "$code" != down ]] || exit 7
  [[ "$code" != 2?? ]] || printf '%s\n' "$message" >>"$STANDIN/sent"
  printf '%s' "$code"
  exit 0
fi
code=$(head -n 1 "$STANDIN/health")
[[ "$code" != down ]] || exit 7
tail -n +2 "$STANDIN/health" >"$output"
printf '%s' "$code"
EOF
cat >"$BIN/date" <<'EOF'
#!/usr/bin/env bash
if [[ "$*" == +%s ]]; then cat "$STANDIN/now"; else exec /bin/date "$@"; fi
EOF
cat >"$BIN/sleep" <<'EOF'
#!/usr/bin/env bash
exec /bin/sleep 0.01
EOF
cat >"$BIN/launchctl" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STANDIN/launchctl-log"
label=${2##*/}
[[ "$1" != bootstrap ]] || label=$(basename "$3" .plist)
mkdir -p "$STANDIN/loaded"
case $1 in
bootstrap)
  if [[ -s "$STANDIN/launchctl-fail" && "$label" == "$(cat "$STANDIN/launchctl-fail-label")" ]]; then
    n=$(cat "$STANDIN/launchctl-fail")
    if ((n > 0)); then
      echo $((n - 1)) >"$STANDIN/launchctl-fail"
      exit 5
    fi
  fi
  touch "$STANDIN/loaded/$label"
  ;;
bootout)
  [[ ! -e "$STANDIN/launchctl-bootout-fail" ]] || exit 5
  [[ -e "$STANDIN/loaded/$label" ]] || exit 3
  rm -f "$STANDIN/loaded/$label"
  ;;
print) [[ -e "$STANDIN/loaded/$label" ]] || exit 113 ;;
esac
EOF
chmod +x "$BIN/curl" "$BIN/date" "$BIN/launchctl" "$BIN/sleep"

write_freesided() {
  mkdir -p "${1%/*}"
  cat >"$1" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STANDIN/freesided-args"
echo "DIAGNOSTICSECRET on stderr" >&2
answer=$(cat "$STANDIN/execution")
case $answer in
hang) exec /bin/sleep 30 ;;
fail) echo "DIAGNOSTICSECRET"; exit 1 ;;
esac
printf '%s\n' "$answer"
EOF
  chmod 755 "$1"
}

use_group_root() {
  TMP=$1
  mkdir "$TMP"
  HOME_DIR=$TMP/home
  PLIST=$HOME_DIR/Library/LaunchAgents/$PROBE_LABEL.plist
  OBSERVER_PLIST=$HOME_DIR/Library/LaunchAgents/$OBSERVER_LABEL.plist
  uid=$(id -u)
  LEAKS=''
  : >"$TMP/all-output"
}
check_leaks() {
  local found
  [[ -d "$TMP/standin" ]] || return 0
  found=$(find "$HOME_DIR" "$TMP/standin" "$TMP/all-output" -type f ! -name config ! -name curl-config \
    ! -name execution ! -name freesided -exec grep -l -e SECRET {} + || true)
  LEAKS=$LEAKS$found
}

# reset: a fresh home and stand-in state; writes a valid prod config holding
# the extra lines given.
reset() {
  check_leaks
  rm -rf "$HOME_DIR" "$TMP/standin"
  export STANDIN=$TMP/standin
  mkdir -p "$STANDIN"
  PROBE_DIR="$HOME_DIR/Library/Application Support/Freeside Liveness Probe/prod"
  OBSERVER_DIR="$HOME_DIR/Library/Application Support/Freeside Liveness Observer/prod"
  mkdir -p "$PROBE_DIR"
  (
    umask 077
    printf 'ntfy_url=%s\nntfy_token=%s\n' "$TOPIC_URL" "$TOKEN" >"$PROBE_DIR/config"
    for line in "$@"; do printf '%s\n' "$line" >>"$PROBE_DIR/config"; done
  )
  echo 200 >"$STANDIN/ntfy-code"
  FREESIDED=$HOME_DIR/Applications/Freeside.app/Contents/Resources/freesided
  write_freesided "$FREESIDED"
  execution_is available available
  : >"$STANDIN/sent"
  : >"$STANDIN/freesided-args"
  : >"$STANDIN/curl-args"
  : >"$STANDIN/curl-config"
  echo 1000000 >"$STANDIN/now"
  up 2026-09-30T10:00:00.123456789Z
}

up() { printf '200\n{"status":"ok","contract_digest":"d","version":"v","started_at":"%s"}\n' "$1" >"$STANDIN/health"; }
down() { echo down >"$STANDIN/health"; }
raw() { printf '%s\n%s\n' "$1" "$2" >"$STANDIN/health"; }
execution_is() { echo "freeside-execution-monitor-v1 $1 $2" >"$STANDIN/execution"; }
execution_answers() { printf '%s\n' "$1" >"$STANDIN/execution"; }
advance_clock() { echo $(($(cat "$STANDIN/now") + $1)) >"$STANDIN/now"; }

# probe <args...>: runs the probe; sets RC and OUT, and keeps every output
# for the leak check.
probe() {
  set +e
  OUT=$(HOME=$HOME_DIR PATH="$BIN:$PATH" LC_ALL=en_US.UTF-8 /bin/bash "$SCRIPT" "$@" 2>&1)
  RC=$?
  set -e
  printf '%s\n' "$OUT" >>"$TMP/all-output"
}

# poll: one check, one minute after the last.
poll() {
  advance_clock 60
  probe check
}

polls() {
  local n=$1
  while ((n > 0)); do
    poll
    n=$((n - 1))
  done
}

PROBE_LABEL=ai.freeside.liveness-probe
OBSERVER_LABEL=ai.freeside.liveness-observer

run_job() {
  local plist="$HOME_DIR/Library/LaunchAgents/$1.plist" argument
  local arguments=()
  [[ -e "$STANDIN/loaded/$1" ]] || return 0
  while IFS= read -r argument; do arguments+=("$argument"); done \
    < <(sed -n 's|^\t\t<string>\(.*\)</string>$|\1|p' "$plist")
  set +e
  OUT=$(HOME=$HOME_DIR PATH="$BIN:$PATH" "${arguments[@]}" 2>&1)
  RC=$?
  set -e
  printf '%s\n' "$OUT" >>"$TMP/all-output"
}

ticks() {
  local n=$1
  while ((n > 0)); do
    advance_clock 60
    run_job "$PROBE_LABEL"
    run_job "$OBSERVER_LABEL"
    n=$((n - 1))
  done
}

lose_job() { rm -f "$STANDIN/loaded/$1"; }
restore_job() { touch "$STANDIN/loaded/$1"; }

sent() { wc -l <"$STANDIN/sent" | tr -d ' '; }
last_sent() { tail -n 1 "$STANDIN/sent"; }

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

refuse_bootstraps() {
  echo "$1" >"$STANDIN/launchctl-fail"
  echo "$2" >"$STANDIN/launchctl-fail-label"
}

polls_cases() {
echo "case: three failed polls alarm once"
reset
poll
expect "the first good poll sends nothing" eq "$(sent)" 0
down
poll
poll
expect "two failures send nothing" eq "$(sent)" 0
poll
expect "the third failure sends one notice" eq "$(sent)" 1
expect "it names the tier and the alarm" eq "$(last_sent)" "Freeside prod daemon unreachable"
expect "a poll during an outage exits 0" eq "$RC" 0
poll
poll
expect "later failures send nothing" eq "$(sent)" 1

echo "case: recovery sends one notice and re-arms"
up 2026-09-30T10:00:00.123456789Z
poll
expect "the good poll sends one recovery notice" eq "$(sent)" 2
expect "it says reachable again" eq "$(last_sent)" "Freeside prod daemon reachable again"
poll
expect "the next good poll sends nothing" eq "$(sent)" 2
down
poll
poll
poll
expect "three more failures alarm again" eq "$(sent)" 3

echo "case: a failure run broken by a good poll does not alarm"
reset
poll
down
poll
poll
up 2026-09-30T10:00:00.123456789Z
poll
down
poll
poll
expect "no three failures in a row, no notice" eq "$(sent)" 0

echo "case: a clean restart is one change and raises nothing"
reset
poll
up 2026-09-30T10:05:00Z
poll
poll
expect "one restart sends nothing" eq "$(sent)" 0

echo "case: three restarts in the window alarm once, then re-arm"
up 2026-09-30T10:06:00Z
poll
expect "two restarts send nothing" eq "$(sent)" 0
up 2026-09-30T10:07:00+02:00
poll
expect "the third restart sends one notice" eq "$(sent)" 1
expect "it says crash-looping" eq "$(last_sent)" "Freeside prod daemon crash-looping"
up 2026-09-30T10:08:00Z
poll
up 2026-09-30T10:09:00Z
poll
expect "more restarts send nothing" eq "$(sent)" 1
advance_clock 600
probe check
expect "a quiet window sends nothing" eq "$(sent)" 1
up 2026-09-30T11:00:00Z
poll
up 2026-09-30T11:01:00Z
poll
expect "two restarts after re-arm send nothing" eq "$(sent)" 1
up 2026-09-30T11:02:00Z
poll
expect "a third after re-arm alarms again" eq "$(sent)" 2

echo "case: a clock stepped back does not pin the crash-loop alarm"
reset
poll
for s in 01 02 03; do
  up "2026-09-30T13:$s:00Z"
  poll
done
expect "three restarts alarm" eq "$(sent)" 1
advance_clock -86400
poll
up 2026-09-30T14:00:00Z
poll
up 2026-09-30T14:01:00Z
poll
up 2026-09-30T14:02:00Z
poll
expect "changes from before the step drop out, so the alarm re-arms" eq "$(sent)" 2

echo "case: restarts spread wider than the window raise nothing"
reset
poll
for s in 01 02 03 04 05; do
  up "2026-09-30T12:$s:00Z"
  advance_clock 300
  probe check
done
expect "one restart every five minutes sends nothing" eq "$(sent)" 0

echo "case: thresholds come from the config"
reset failure_count=1 restart_count=2 restart_window=120
poll
down
poll
expect "failure_count=1 alarms on the first failure" eq "$(sent)" 1
up 2026-09-30T10:00:00.123456789Z
poll
expect "then recovers" eq "$(sent)" 2
up 2026-09-30T10:01:00Z
poll
up 2026-09-30T10:02:00Z
poll
expect "restart_count=2 alarms on the second restart" eq "$(sent)" 3
reset restart_count=2 restart_window=120
poll
up 2026-09-30T10:01:00Z
poll
up 2026-09-30T10:02:00Z
advance_clock 120
probe check
expect "restarts a full window apart fall outside restart_window=120" eq "$(sent)" 0

echo "case: a malformed health answer is a failed poll"
# shellcheck disable=SC2016 # the $(...) body is a literal injection attempt
for answer in \
  '500|{"status":"ok","started_at":"2026-09-30T10:00:00Z"}' \
  '200|not json' \
  '200|{"status":"degraded","started_at":"2026-09-30T10:00:00Z"}' \
  '200|{"status":"ok"}' \
  '200|{"status":"ok","started_at":"yesterday"}' \
  '200|{"status":"ok","started_at":"2026-09-30 10:00:00"}' \
  '200|{"status":"ok","started_at":"$(touch pwned)"}'; do
  reset failure_count=1
  poll
  raw "${answer%%|*}" "${answer#*|}"
  poll
  expect "answer ${answer} alarms" eq "$(sent)" 1
  expect "answer ${answer} is logged as a failed poll" has "$OUT" "poll failed:"
done
expect "no health body was executed" test ! -e pwned
reset
raw 200 '{ "status" : "ok", "started_at" : "2026-09-30T10:00:00Z" }'
poll
expect "a spaced body is a good poll" eq "$OUT" ""

echo "case: a failed send is retried on the next poll"
reset
poll
down
echo 503 >"$STANDIN/ntfy-code"
poll
poll
poll
expect "a rejected send is not delivered" eq "$(sent)" 0
expect "the failed send exits 1" eq "$RC" 1
expect "it is logged by status" has "$OUT" "ntfy send failed: http 503"
echo down >"$STANDIN/ntfy-code"
poll
expect "an unreachable ntfy is logged" has "$OUT" "ntfy send failed: no answer"
echo 200 >"$STANDIN/ntfy-code"
poll
expect "the next poll sends the notice" eq "$(sent)" 1
poll
expect "and only once" eq "$(sent)" 1
up 2026-09-30T10:00:00.123456789Z
echo 503 >"$STANDIN/ntfy-code"
poll
echo 200 >"$STANDIN/ntfy-code"
poll
expect "an undelivered recovery notice is retried" eq "$(sent)" 2
expect "as the recovery notice" eq "$(last_sent)" "Freeside prod daemon reachable again"

echo "case: an undelivered crash-loop notice outlives the window thinning"
# Changes at minutes 0, 8, and 9 alarm; the retry at minute 10 sees the
# first change leave the window, leaving two, below restart_count.
reset
poll
up 2026-09-30T15:00:00Z
poll
up 2026-09-30T15:08:00Z
advance_clock 420
poll
up 2026-09-30T15:09:00Z
echo 503 >"$STANDIN/ntfy-code"
poll
expect "the failed crash-loop send is not delivered" eq "$(sent)" 0
echo 200 >"$STANDIN/ntfy-code"
poll
expect "the retry still sends it" eq "$(sent)" 1
expect "as the crash-loop notice" eq "$(last_sent)" "Freeside prod daemon crash-looping"
poll
expect "and only once" eq "$(sent)" 1

echo "case: the config must be a private regular file"
reset
chmod 644 "$PROBE_DIR/config"
probe check
expect "mode 0644 is refused" eq "$RC" 2
expect "with a reason" has "$OUT" "must be a private (0600) regular file"
reset
mv "$PROBE_DIR/config" "$TMP/real-config"
ln -s "$TMP/real-config" "$PROBE_DIR/config"
probe check
expect "a symlink is refused" eq "$RC" 2
rm "$PROBE_DIR/config"
ln "$TMP/real-config" "$PROBE_DIR/config"
probe check
expect "a hard link is refused" eq "$RC" 2
rm -f "$PROBE_DIR/config" "$TMP/real-config"
probe check
expect "a missing config is refused" eq "$RC" 2
reset
chmod 400 "$PROBE_DIR/config"
probe check
expect "mode 0400 is accepted" eq "$RC" 0
for bad in 'nfty_url=https://x' 'ntfy_url=https://again' 'no equals sign' \
  'failure_count=0' 'restart_window=10m' 'health_url=file:///etc/passwd' \
  'ntfy_token=has space' 'ntfy_token=quote"d'; do
  reset "$bad"
  probe check
  expect "config line \"$bad\" is refused" eq "$RC" 2
done
reset
printf 'ntfy_url=http://ntfy.example/t\n' >"$PROBE_DIR/config"
probe check
expect "a plain-http ntfy_url is refused" eq "$RC" 2
reset
printf 'ntfy_url=%s\n' "$TOPIC_URL" >"$PROBE_DIR/config"
probe notify-test
expect "a config without a token is accepted" eq "$RC" 0
expect "and sends no Authorization header" eq "$(grep -c Authorization "$STANDIN/curl-config")" 0

echo "case: a config error never echoes the line"
for bad in "$TOPIC_URL" "ntfy_url: $TOPIC_URL" "ntfy_token $TOKEN=" "$TOKEN=="; do
  reset "$bad"
  probe check
  expect "a stray secret line is refused" eq "$RC" 2
  expect "and the error names only the line number" has "$OUT" "line 3 of"
done

echo "case: the probe ignores ~/.curlrc and targets the configured health URL"
reset health_url=http://127.0.0.1:9999/health
poll
expect "curl runs with -q" has "$(head -n 1 "$STANDIN/curl-args")" "-q "
expect "the configured health URL is polled" has "$(head -n 1 "$STANDIN/curl-args")" "http://127.0.0.1:9999/health"
reset
poll
expect "prod defaults to port 7331" has "$(head -n 1 "$STANDIN/curl-args")" "http://127.0.0.1:7331/health"

echo "case: notify-test sends one notice"
reset
probe notify-test
expect "notify-test exits 0" eq "$RC" 0
expect "notify-test sends a test notice" eq "$(last_sent)" "Freeside prod liveness probe test notice"
echo 500 >"$STANDIN/ntfy-code"
probe notify-test
expect "a failed test notice exits 1" eq "$RC" 1

echo "case: the topic and token reach curl only on standard input"
expect "the stand-in received the topic on stdin" has "$(cat "$STANDIN/curl-config")" "url = \"$TOPIC_URL\""
expect "and the token as a header" has "$(cat "$STANDIN/curl-config")" "header = \"Authorization: Bearer $TOKEN\""
check_leaks
expect "neither appears in output, curl arguments, notices, or probe files" eq "$LEAKS" ""

echo "case: install writes the plist and loads it; uninstall reverses both"
reset poll_interval=45
poll
probe install
expect "install exits 0" eq "$RC" 0
expect "the plist exists" test -f "$PLIST"
expect "the plist names the label" has "$(cat "$PLIST")" "<string>ai.freeside.liveness-probe</string>"
expect "the plist runs the installed copy" has "$(cat "$PLIST")" "<string>$PROBE_DIR/daemon-liveness-probe.sh</string>"
expect "the plist polls at poll_interval" has "$(cat "$PLIST")" "<integer>45</integer>"
expect "the plist runs at load" has "$(cat "$PLIST")" "<key>RunAtLoad</key>"
expect "the installed copy matches the script" cmp -s "$SCRIPT" "$PROBE_DIR/daemon-liveness-probe.sh"
if command -v plutil >/dev/null; then
  expect "the plist is well-formed" plutil -lint -s "$PLIST"
fi
expect "launchctl bootstraps the plist" has "$(cat "$STANDIN/launchctl-log")" "bootstrap gui/$uid $PLIST"
probe uninstall
expect "uninstall exits 0" eq "$RC" 0
expect "launchctl boots it out" eq "$(tail -n 1 "$STANDIN/launchctl-log")" "bootout gui/$uid/ai.freeside.liveness-probe"
expect "the plist is gone" test ! -e "$PLIST"
expect "the installed copy is gone" test ! -e "$PROBE_DIR/daemon-liveness-probe.sh"
expect "the alarm state is gone" test ! -e "$PROBE_DIR/state"
expect "the config is kept" test -f "$PROBE_DIR/config"
probe uninstall
expect "uninstall of an unloaded agent exits 0" eq "$RC" 0
expect "and says so" has "$OUT" "was not loaded"

echo "case: a failed bootout keeps the agent's files"
reset
probe install
touch "$STANDIN/launchctl-bootout-fail"
probe uninstall
expect "a failed bootout fails the uninstall" eq "$RC" 1
expect "with a reason" has "$OUT" "launchctl bootout failed"
expect "the plist is kept" test -f "$PLIST"
expect "the installed copy is kept" test -f "$PROBE_DIR/daemon-liveness-probe.sh"
rm "$STANDIN/launchctl-bootout-fail"
probe uninstall
expect "a retried uninstall succeeds" eq "$RC" 0
expect "and removes the plist" test ! -e "$PLIST"

echo "case: install retries a bootstrap refused during teardown"
reset
refuse_bootstraps 1 "$PROBE_LABEL"
probe install
expect "one refusal is retried" eq "$RC" 0
expect "bootstrap ran twice" eq "$(grep -c "^bootstrap.*/$PROBE_LABEL.plist" "$STANDIN/launchctl-log")" 2
reset
refuse_bootstraps 3 "$PROBE_LABEL"
probe install
expect "three refusals fail the install" eq "$RC" 1
}

execution_cases() {
echo "case: a daemon that answers but cannot execute alarms"
reset
polls 2
execution_is unavailable not_checked
polls 2
expect "two unavailable polls send nothing" eq "$(sent)" 0
poll
expect "the third sends one notice" eq "$(sent)" 1
expect "it says execution is unavailable" eq "$(last_sent)" "Freeside prod execution unavailable"
polls 6
expect "a lasting outage sends nothing more" eq "$(sent)" 1
expect "health answered throughout" eq "$(grep -c '^failures=0$' "$PROBE_DIR/state")" 1
execution_is available available
polls 3
expect "recovery sends one notice" eq "$(sent)" 2
expect "it says execution is available again" eq "$(last_sent)" "Freeside prod execution available again"
execution_is unavailable not_checked
polls 3
expect "a second outage alarms again" eq "$(sent)" 3

echo "case: a blocked required review alarms while execution is available"
reset
poll
execution_is available blocked
polls 3
expect "three blocked polls send one notice" eq "$(sent)" 1
expect "it says the required review is blocked" eq "$(last_sent)" "Freeside prod required review blocked"
polls 6
expect "a lasting block sends nothing more" eq "$(sent)" 1
execution_is available available
polls 2
expect "a valid pass sends one recovery notice" eq "$(sent)" 2
expect "it says review can start again" eq "$(last_sent)" "Freeside prod required review can start again"
execution_is available blocked
polls 3
expect "a second block alarms again" eq "$(sent)" 3

echo "case: a blocked required review alarms beside unknown execution"
reset
execution_is unknown available
polls 3
expect "unknown execution sends one notice" eq "$(cat "$STANDIN/sent")" "Freeside prod execution checks incomplete"
execution_is unknown blocked
polls 3
expect "a later block sends its own" eq "$(last_sent)" "Freeside prod required review blocked"
polls 3
expect "neither repeats" eq "$(sent)" 2

echo "case: deliberate and ordinary states stay quiet"
for state in 'stopped not_checked' 'stopped blocked' 'stopped unknown' 'available not_checked' 'available available'; do
  reset
  execution_is "${state% *}" "${state#* }"
  polls 5
  expect "\"$state\" sends nothing" eq "$(sent)" 0
done
reset
execution_is unavailable not_checked
polls 2
execution_is available available
poll
execution_is unavailable not_checked
polls 2
expect "a brief fault sends nothing" eq "$(sent)" 0

echo "case: a start-up and an update each get their own bounded grace"
for case in 'starting startup 60' 'updating update 720'; do
  read -r word name interval <<<"$case"
  reset "poll_interval=$interval"
  execution_is "$word" not_checked
  polls 9
  expect "nine tenths of the $name grace sends nothing" eq "$(sent)" 0
  poll
  expect "all of it sends one notice" eq "$(sent)" 1
  expect "it says the $name is stuck" eq "$(last_sent)" "Freeside prod $name stuck"
  polls 5
  expect "a longer $name sends nothing more" eq "$(sent)" 1
  execution_is available available
  polls 2
  expect "its end sends one notice" eq "$(sent)" 2
  expect "it says the $name finished" eq "$(last_sent)" "Freeside prod $name finished"
done
}

recovery_answers_cases() {
echo "case: only a good answer clears an outage"
for state in 'stopped not_checked' 'stopped available' 'unavailable available' 'starting not_checked' \
  'updating blocked' 'unknown not_checked' 'available unknown'; do
  reset
  execution_is unavailable blocked
  polls 3
  expect "both faults alarm in one poll" eq "$(sent)" 2
  execution_is "${state% *}" "${state#* }"
  polls 5
  expect "\"$state\" never announces that review can start" eq "$(grep -c 'can start again' "$STANDIN/sent")" 0
  [[ "$state" == 'available unknown' ]] ||
    expect "\"$state\" never announces that execution is available" eq "$(grep -c 'available again' "$STANDIN/sent")" 0
done
reset
execution_is unavailable not_checked
polls 3
down
polls 4
expect "a daemon that stops answering adds only its own notice" eq "$(sent)" 2
up 2026-09-30T10:00:00.123456789Z
execution_is available available
polls 2
expect "each alarm recovers once" eq "$(sent)" 4
}

unusable_answers_cases() {
echo "case: an unusable answer is unknown coverage, never health"
PREFIX=freeside-execution-monitor-v1
for answer in fail hang '' "$PREFIX available" "$PREFIX available available extra" \
  "$PREFIX fine available" "$PREFIX available fine" 'freeside-execution-monitor-v2 available available' \
  "x $PREFIX available available" "$PREFIX available available"$'\n'"DIAGNOSTICSECRET" 'DIAGNOSTICSECRET' $'\xff\xfe'; do
  reset failure_count=1
  execution_is unavailable not_checked
  poll
  execution_answers "$answer"
  poll
  expect "answer \"$answer\" alarms" eq "$(last_sent)" "Freeside prod execution checks incomplete"
  poll
  expect "answer \"$answer\" clears nothing and repeats nothing" eq "$(sent)" 2
done
execution_is available available
poll
expect "no poll leaves its scratch file" test -z "$(find "$PROBE_DIR" -name 'body.*')"
expect "a usable answer recovers coverage" has "$(cat "$STANDIN/sent")" "Freeside prod execution checks complete again"
reset
execution_answers fail
polls 2
expect "two unusable answers send nothing" eq "$(sent)" 0

echo "case: only a trusted freesided runs"
reset "freesided_path=$TMP/absent" failure_count=1
poll
expect "a missing freesided is unknown coverage" eq "$(last_sent)" "Freeside prod execution checks incomplete"
write_freesided "$TMP/writable/freesided"
chmod 775 "$TMP/writable/freesided"
reset "freesided_path=$TMP/writable/freesided" failure_count=1
poll
expect "a group-writable freesided is refused" eq "$(last_sent)" "Freeside prod execution checks incomplete"
expect "and never runs" test ! -s "$STANDIN/freesided-args"
ln -sf "$FREESIDED" "$TMP/writable/link"
reset "freesided_path=$TMP/writable/link" failure_count=1
poll
expect "a symlinked freesided never runs" test ! -s "$STANDIN/freesided-args"
reset freesided_path=freesided
probe check
expect "a relative freesided_path is refused" eq "$RC" 2
reset db_path=freeside.db
probe check
expect "a relative db_path is refused" eq "$RC" 2
reset
poll
expect "freesided gets the monitor command and prod's database" eq "$(cat "$STANDIN/freesided-args")" \
  "execution monitor -db $HOME_DIR/Library/Application Support/Freeside/daemon/freeside.db"

echo "case: a remote health_url is liveness only"
for url in https://prod.example/health http://127.0.0.1.example/health http://localhost.example:7331/health; do
  reset "health_url=$url"
  execution_is unavailable blocked
  polls 4
  expect "$url sends nothing" eq "$(sent)" 0
  expect "$url asks no local daemon" test ! -s "$STANDIN/freesided-args"
done
}

two_jobs_cases() {
echo "case: simultaneous alarms are delivered, retried, and kept apart"
reset
execution_is unavailable blocked
polls 2
printf '200\ndown\n' >"$STANDIN/ntfy-queue"
poll
expect "one accepted and one timed-out notice deliver one" eq "$(cat "$STANDIN/sent")" "Freeside prod execution unavailable"
expect "the failed delivery exits 1" eq "$RC" 1
echo 503 >"$STANDIN/ntfy-code"
poll
expect "a rejected retry delivers nothing" eq "$(sent)" 1
echo 200 >"$STANDIN/ntfy-code"
poll
expect "the next retry sends only the undelivered one" eq "$(sent)" 2
expect "as the review notice" eq "$(last_sent)" "Freeside prod required review blocked"
polls 3
expect "and nothing repeats" eq "$(sent)" 2
execution_is available available
printf '503\n200\n' >"$STANDIN/ntfy-queue"
polls 3
expect "each recovery is delivered once" eq "$(sent)" 4
reset
echo 503 >"$STANDIN/ntfy-code"
execution_is unavailable not_checked
polls 4
echo 200 >"$STANDIN/ntfy-code"
execution_is available available
polls 2
expect "an outage that ends before delivery sends nothing" eq "$(sent)" 0

echo "case: install sets up two jobs that watch each other"
reset poll_interval=60
probe install
expect "install exits 0" eq "$RC" 0
expect "install names what it watches" has "$OUT" "prod watches liveness, execution, and required review"
expect "the observer has its own plist" test -f "$OBSERVER_PLIST"
expect "the observer runs its own copy" has "$(cat "$OBSERVER_PLIST")" "<string>$OBSERVER_DIR/daemon-liveness-probe.sh</string>"
expect "the copy matches the script" cmp -s "$SCRIPT" "$OBSERVER_DIR/daemon-liveness-probe.sh"
expect "install verifies the observer" has "$(cat "$STANDIN/launchctl-log")" "print gui/$uid/$OBSERVER_LABEL"
expect "the observer's config holds only the delivery settings" eq "$(cat "$OBSERVER_DIR/config")" \
  "ntfy_url=$TOPIC_URL"$'\n'"ntfy_token=$TOKEN"
expect "the observer's config is private" test -z "$(find "$OBSERVER_DIR/config" -perm +077 2>/dev/null || find "$OBSERVER_DIR/config" -perm /077)"
expect "neither plist holds a secret" eq "$(cat "$OBSERVER_PLIST" "$PLIST" | grep -c SECRET)" 0
if command -v plutil >/dev/null; then
  expect "the observer's plist is well-formed" plutil -lint -s "$OBSERVER_PLIST"
fi
ticks 12
expect "two healthy jobs send nothing" eq "$(sent)" 0
probe notify-test
expect "notify-test sends through both configs" eq "$(cat "$STANDIN/sent")" \
  "Freeside prod liveness probe test notice"$'\n'"Freeside prod liveness observer test notice"

echo "case: each job reports the other's end once, and its return once"
for lost in probe observer; do
  reset
  probe install
  ticks 2
  lose_job "ai.freeside.liveness-$lost"
  ticks 5
  expect "five polls without the $lost send nothing" eq "$(sent)" 0
  ticks 2
  expect "the sixth without a new heartbeat sends one notice" eq "$(sent)" 1
  expect "it names the $lost" eq "$(last_sent)" "Freeside prod liveness $lost not reporting"
  ticks 8
  expect "a lasting loss of the $lost sends nothing more" eq "$(sent)" 1
  restore_job "ai.freeside.liveness-$lost"
  ticks 3
  expect "the $lost's return sends one notice" eq "$(sent)" 2
  expect "it says the $lost reports again" eq "$(last_sent)" "Freeside prod liveness $lost reporting again"
  lose_job "ai.freeside.liveness-$lost"
  ticks 7
  expect "a second loss of the $lost alarms again" eq "$(sent)" 3

  reset
  probe install
  lose_job "ai.freeside.liveness-$lost"
  ticks 5
  expect "installation gives the $lost its grace" eq "$(sent)" 0
  ticks 1
  expect "a $lost that never ran alarms" eq "$(last_sent)" "Freeside prod liveness $lost not reporting"
done
}

broken_jobs_cases() {
echo "case: a broken job, state, heartbeat, or clock can't keep the monitor quiet"
break_probe() {
  case $1 in
  "a missing script") rm -f "$PROBE_DIR/daemon-liveness-probe.sh" ;;
  "a refused config") chmod 644 "$PROBE_DIR/config" ;;
  "a corrupt state") echo garbage >"$PROBE_DIR/state" ;;
  "an unwritable directory") chmod 500 "$PROBE_DIR" ;;
  "a corrupt heartbeat")
    lose_job "$PROBE_LABEL"
    echo garbage >"$PROBE_DIR/heartbeat"
    ;;
  "an unreadable heartbeat")
    lose_job "$PROBE_LABEL"
    rm -f "$PROBE_DIR/heartbeat"
    mkdir "$PROBE_DIR/heartbeat"
    ;;
  "a clock stepped back")
    lose_job "$PROBE_LABEL"
    advance_clock -864000
    ;;
  "a clock stepped forward")
    lose_job "$PROBE_LABEL"
    advance_clock 864000
    ;;
  esac
}
for fault in "a missing script" "a refused config" "a corrupt state" "an unwritable directory" \
  "a corrupt heartbeat" "an unreadable heartbeat" "a clock stepped back" "a clock stepped forward"; do
  reset
  probe install
  ticks 1
  break_probe "$fault"
  ticks 7
  chmod 700 "$PROBE_DIR"
  expect "$fault alarms once" eq "$(cat "$STANDIN/sent")" "Freeside prod liveness probe not reporting"
done
reset
probe install
ticks 1
echo garbage >"$OBSERVER_DIR/state"
ticks 7
expect "a corrupt observer state alarms" eq "$(cat "$STANDIN/sent")" "Freeside prod liveness observer not reporting"
probe install
expect "a reinstall removes the corrupt state" has "$OUT" "removed the unreadable alarm state of $OBSERVER_LABEL"
ticks 2
expect "and the observer reports again" eq "$(last_sent)" "Freeside prod liveness observer reporting again"
reset
probe install
ticks 2
advance_clock -864000
ticks 3
advance_clock 1728000
ticks 3
expect "a changed clock alone sends nothing" eq "$(sent)" 0
}

stateless_jobs_cases() {
echo "case: a fault that stops both jobs keeping state is still told, once an hour"
break_states() {
  case $1 in
  "two corrupt states") echo garbage | tee "$PROBE_DIR/state" >"$OBSERVER_DIR/state" ;;
  "two unwritable directories") chmod 500 "$PROBE_DIR" "$OBSERVER_DIR" ;;
  esac
}
for fault in "two corrupt states" "two unwritable directories"; do
  reset
  probe install
  echo 1000700 >"$STANDIN/now"
  break_states "$fault"
  ticks 1
  expect "$fault wait for the hour" eq "$(sent)" 0
  expect "$fault complete no poll" eq "$RC" 2
  expect "$fault are logged" has "$OUT" "cannot keep the alarm state"
  echo 1000740 >"$STANDIN/now"
  ticks 60
  expect "$fault are told twice by each job in an hour" eq "$(sort "$STANDIN/sent" | uniq -c | sed 's/^ *//')" \
    "2 Freeside prod liveness observer cannot keep its state"$'\n'"2 Freeside prod liveness probe cannot keep its state"
  chmod 700 "$PROBE_DIR" "$OBSERVER_DIR"
done
}

installs_cases() {
echo "case: only a completed scheduled poll counts as a heartbeat"
reset
probe install
lose_job "$PROBE_LABEL"
poll
expect "a check run by hand writes no heartbeat" test ! -e "$PROBE_DIR/heartbeat"
restore_job "$PROBE_LABEL"
ticks 1
beat=$(cat "$PROBE_DIR/heartbeat")
down
echo 503 >"$STANDIN/ntfy-code"
ticks 2
expect "a completed poll writes a new heartbeat" test "$beat" != "$(cat "$PROBE_DIR/heartbeat")"
beat=$(cat "$PROBE_DIR/heartbeat")
ticks 1
expect "a poll that can't deliver its notice writes none" eq "$beat" "$(cat "$PROBE_DIR/heartbeat")"
probe observe
expect "the observer runs only as a scheduled job" eq "$RC" 2

echo "case: install upgrades the old single job and repairs a missing script"
reset
probe install
lose_job "$OBSERVER_LABEL"
rm -rf "$OBSERVER_DIR" "$OBSERVER_PLIST" "$PROBE_DIR/daemon-liveness-probe.sh"
(
  umask 077
  printf 'failures=4\nunreachable=1\nstarted_at=2026-09-30T10:00:00.123456789Z\nchanges=\ncrash_loop=0\ncrash_loop_owed=0\n' >"$PROBE_DIR/state"
)
cp "$PROBE_DIR/config" "$TMP/config-before"
probe install
expect "the upgrade exits 0" eq "$RC" 0
expect "both jobs are loaded" eq "$(find "$STANDIN/loaded" -type f | wc -l | tr -d ' ')" 2
expect "the config is unchanged" cmp -s "$TMP/config-before" "$PROBE_DIR/config"
ticks 3
expect "the old job's outage recovers once" eq "$(cat "$STANDIN/sent")" "Freeside prod daemon reachable again"

echo "case: a repeated install keeps private settings and raised alarms"
execution_is unavailable not_checked
ticks 3
expect "the outage alarms" eq "$(sent)" 2
(umask 077 && printf 'ntfy_url=https://ntfy.example/SECRETTOPICother\n' >"$OBSERVER_DIR/config")
probe install
expect "a repeated install exits 0" eq "$RC" 0
expect "it says the observer's settings differ" has "$OUT" "kept the observer's own ntfy settings"
expect "and keeps them" eq "$(cat "$OBSERVER_DIR/config")" "ntfy_url=https://ntfy.example/SECRETTOPICother"
ticks 8
expect "a raised alarm isn't repeated" eq "$(sent)" 2
echo stray >>"$OBSERVER_DIR/config"
: >"$STANDIN/launchctl-log"
probe install
expect "an invalid observer config is refused" eq "$RC" 2
expect "before any job is touched" test ! -s "$STANDIN/launchctl-log"

echo "case: a partial install names what runs, and a rerun repairs it"
for failed in probe observer; do
  other=observer
  [[ "$failed" == probe ]] || other=probe
  reset
  refuse_bootstraps 3 "ai.freeside.liveness-$failed"
  probe install
  expect "a failed $failed fails the install" eq "$RC" 1
  expect "it says the $failed isn't loaded" has "$OUT" "ai.freeside.liveness-$failed is NOT loaded"
  expect "and that the $other is" has "$OUT" "ai.freeside.liveness-$other is loaded"
  ticks 6
  expect "the $other reports the missing $failed" eq "$(cat "$STANDIN/sent")" "Freeside prod liveness $failed not reporting"
  probe install
  expect "a rerun repairs the $failed" eq "$RC" 0
  ticks 2
  expect "and it reports again" eq "$(last_sent)" "Freeside prod liveness $failed reporting again"
done
reset
probe install
chmod 500 "$HOME_DIR/Library/LaunchAgents"
probe install
chmod 700 "$HOME_DIR/Library/LaunchAgents"
expect "an unwritable LaunchAgents fails the install" eq "$RC" 1
expect "and leaves the running probe loaded" has "$OUT" "$PROBE_LABEL is loaded"
expect "and the running observer" has "$OUT" "$OBSERVER_LABEL is loaded"
expect "with no temporary file left behind" eq "$(find "$PROBE_DIR" "$OBSERVER_DIR" -name '*.??????' | wc -l | tr -d ' ')" 0

echo "case: uninstall removes only its own files, and only once both jobs stop"
reset
probe install
ticks 1
for dir in "$PROBE_DIR" "$OBSERVER_DIR"; do
  echo log >"$dir/kept.log"
  echo other >"$dir/other"
done
touch "$HOME_DIR/Library/LaunchAgents/other.plist" "$STANDIN/launchctl-bootout-fail"
probe uninstall
expect "a job that stays loaded fails the uninstall" eq "$RC" 1
expect "and keeps both jobs loaded" eq "$(find "$STANDIN/loaded" -type f | wc -l | tr -d ' ')" 2
expect "and keeps both scripts" test -f "$PROBE_DIR/daemon-liveness-probe.sh" -a -f "$OBSERVER_DIR/daemon-liveness-probe.sh"
rm "$STANDIN/launchctl-bootout-fail"
probe uninstall
expect "uninstall exits 0" eq "$RC" 0
expect "only configs, logs, and other files are left" eq \
  "$(cd "$HOME_DIR/Library" && find "Application Support/Freeside Liveness Probe" "Application Support/Freeside Liveness Observer" LaunchAgents -type f | sort)" \
  "Application Support/Freeside Liveness Observer/prod/config
Application Support/Freeside Liveness Observer/prod/kept.log
Application Support/Freeside Liveness Observer/prod/other
Application Support/Freeside Liveness Probe/prod/config
Application Support/Freeside Liveness Probe/prod/kept.log
Application Support/Freeside Liveness Probe/prod/other
LaunchAgents/other.plist"

echo "case: the dev tier uses its own label, directory, and port"
reset
DEV_DIR="$HOME_DIR/Library/Application Support/Freeside Liveness Probe/dev"
mkdir -p "$DEV_DIR"
(umask 077 && printf 'ntfy_url=%s\n' "$TOPIC_URL" >"$DEV_DIR/config")
probe install --tier dev
expect "dev install exits 0" eq "$RC" 0
expect "dev has its own plist" test -f "$HOME_DIR/Library/LaunchAgents/ai.freeside.liveness-probe.dev.plist"
expect "dev runs check --tier dev" has "$(cat "$HOME_DIR/Library/LaunchAgents/ai.freeside.liveness-probe.dev.plist")" "<string>dev</string>"
advance_clock 60
probe check --tier dev
expect "dev defaults to port 7332" has "$(tail -n 1 "$STANDIN/curl-args")" "http://127.0.0.1:7332/health"
rm -f "$PROBE_DIR/config"
probe install
expect "install refuses a missing config" eq "$RC" 2

echo "case: usage errors"
probe
expect "no command is a usage error" eq "$RC" 2
probe check --tier staging
expect "an unknown tier is a usage error" eq "$RC" 2
probe status
expect "an unknown command is a usage error" eq "$RC" 2
}

CASE_GROUP_SECONDS='polls:7 execution:10 recovery_answers:6 unusable_answers:10 two_jobs:9 broken_jobs:8 stateless_jobs:7 installs:6'

run_case_group() {
  case $1 in
  polls) polls_cases ;;
  execution) execution_cases ;;
  recovery_answers) recovery_answers_cases ;;
  unusable_answers) unusable_answers_cases ;;
  two_jobs) two_jobs_cases ;;
  broken_jobs) broken_jobs_cases ;;
  stateless_jobs) stateless_jobs_cases ;;
  installs) installs_cases ;;
  *) return 1 ;;
  esac
}

run_group_lane() {
  local group started
  for group in $(tr ' ' '\n' <<<"$CASE_GROUP_SECONDS" | sort -t: -k2,2nr | cut -d: -f1); do
    (set -C && : >"$RESULTS/$group.claim") 2>/dev/null || continue
    started=$SECONDS
    set +e
    (
      set -e
      use_group_root "$TMP/group-$group"
      run_case_group "$group"
      check_leaks
      printf '%s' "$LEAKS" >"$RESULTS/$group.leaks"
      printf '%s %s\n' "$pass" "$fail" >"$RESULTS/$group.counts"
    ) >"$RESULTS/$group.log" 2>&1
    echo "$group took $((SECONDS - started))s" >>"$RESULTS/$group.log"
    set -e
  done
}

listed_groups=$(tr ' ' '\n' <<<"$CASE_GROUP_SECONDS" | cut -d: -f1 | sort)
defined_groups=$(declare -F | sed -n 's/^declare -f \(.*\)_cases$/\1/p' | sort)
if [[ $listed_groups != "$defined_groups" ]]; then
  echo "CASE_GROUP_SECONDS must list each <group>_cases function once" >&2
  exit 1
fi

RESULTS=$TMP/results
mkdir "$RESULTS"
set -m
for ((lane = 0; lane < workers; lane++)); do
  run_group_lane &
  lane_pids+=("$!")
done
set +m
wait
lane_pids=()

RC=0
OUT=''
LEAKS=''
for group in $(tr ' ' '\n' <<<"$CASE_GROUP_SECONDS" | cut -d: -f1); do
  cat "$RESULTS/$group.log"
  if read -r group_pass group_fail <"$RESULTS/$group.counts"; then
    pass=$((pass + group_pass))
    fail=$((fail + group_fail))
    LEAKS=$LEAKS$(cat "$RESULTS/$group.leaks")
  else
    fail=$((fail + 1))
    echo "FAIL: the $group case group ended before it reported its counts"
  fi
done

echo "case: no secret or diagnostic text leaves the private configs"
expect "none appeared in any case's output, curl arguments, notices, or files" eq "$LEAKS" ""

echo "case: the probe is executable, as the setup guide runs it"
expect "the script carries the executable bit" test -x "$SCRIPT"

echo
echo "passed $pass assertion(s), failed $fail"
if [ "$fail" -gt 0 ]; then
  exit 1
fi
