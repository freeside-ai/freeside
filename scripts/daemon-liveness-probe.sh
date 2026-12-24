#!/usr/bin/env bash
# daemon-liveness-probe.sh — tell the operator over ntfy when the daemon is
# dead, crash-looping, or unable to do its work, or when this monitor itself
# stops.
#
# Usage: daemon-liveness-probe.sh <check|install|uninstall|notify-test>
#                                 [--tier prod|dev]
#
# Two per-user LaunchAgents run outside the daemon process (plan §5.2),
# because the daemon's own ntfy channel cannot deliver its own death notice.
# The probe (`check`) watches the daemon. The observer (`observe`) watches
# the probe, and the probe watches the observer, so the operator hears when
# either one stops. launchd starts every poll of each, so a poll that
# crashes loses only that poll.
#
# Alarms (each fires once, then stays quiet until it re-arms):
#   unreachable   `failure_count` polls in a row fail. A poll fails unless it
#                 gets HTTP 200 and a body with "status":"ok" and an RFC 3339
#                 started_at. Re-arms on the next good poll, which sends one
#                 "reachable again" notice.
#   crash loop    started_at changes `restart_count` times within
#                 `restart_window` seconds, meaning the supervisor keeps
#                 respawning the daemon. One clean restart is one change and
#                 raises nothing. Re-arms once no change is left in the window.
#   execution     the daemon answers but cannot run unattended work:
#                 `failure_count` polls report no driver, a closed unattended
#                 gate, a crash-loop hold, or writers that would be refused. An
#                 operator's pause or stop raises nothing.
#   startup       start-up checks last `startup_grace` seconds of polls.
#   update        an update drain or a CLI adoption, which waits for running
#                 attempts, lasts `update_grace` seconds of polls.
#   review        `failure_count` polls report that the configured primary
#                 reviewer has no usable launch, agent, or sign-in, no
#                 current passing proof of its own adapter, or a daemon host
#                 whose cordon proof failed. A pass says only that the reviewer
#                 may start, not that a review will succeed, and clears the
#                 alarm only while nothing else is known to hold work.
#   coverage      `failure_count` polls get no usable answer to the four
#                 checks above.
#   peer          the other job completes no poll for 3 of its intervals plus
#                 180 seconds, counted in this job's own polls from its
#                 install, so a job that never ran alarms too.
#   state         a job cannot read or save its alarm state, for example on a
#                 full disk. It cannot remember what it sent, so it sends this
#                 notice in the first two polls of each clock hour until the
#                 state works, with no recovery notice, and completes no poll.
# The execution, startup, update, review, and coverage alarms run only for prod
# with a loopback health_url. They ask the installed app's `freesided
# execution monitor`, which reads the running daemon over its control socket
# and changes nothing. Dev, and a health_url on another host, get the
# unreachable, crash-loop, and peer alarms alone.
#
# An alarm counts as raised or cleared only after ntfy accepts its notice; a
# failed send is retried on the next poll. A crash-loop notice stays owed
# until it is delivered, even once the window no longer holds enough
# changes. Any other notice is dropped if the fault ends before it is
# delivered: the operator was never told, so no recovery notice follows
# either. Only a good answer clears an alarm; a missing one never does. A
# notice names only the tier and the alarm: no hostname, address, version, or
# cause. `freesided execution status` and `freesided inspect` give the cause.
#
# Operator setup (macOS):
#   1. Choose an unguessable ntfy topic, for example the output of
#      `openssl rand -hex 16`, and subscribe to it in an ntfy client on the
#      phone. The topic is its own capability: anyone who knows it can read
#      it. It cannot be a device topic from pairing, because the daemon
#      derives those from a key only it holds. The alarms need no Freeside
#      app, paired device, or Freeside notification setting.
#   2. Write the config for the tier, one key=value per line, private to you:
#        dir="$HOME/Library/Application Support/Freeside Liveness Probe/prod"
#        mkdir -p "$dir" && chmod 700 "$dir"
#        (umask 077; printf 'ntfy_url=https://ntfy.sh/<topic>\n' >"$dir/config")
#      Keys (only these; the file is read, never sourced):
#        ntfy_url          required; https URL of the topic
#        ntfy_token        optional; access token for a protected topic
#        health_url        default http://127.0.0.1:7331/health (prod),
#                          http://127.0.0.1:7332/health (dev)
#        poll_interval     seconds between polls, default 60 (read by install)
#        failure_count     bad polls that alarm, default 3
#        restart_count     started_at changes that alarm, default 3
#        restart_window    seconds those changes must fall within, default 600
#        startup_grace     seconds start-up checks may take, default 600
#        update_grace      seconds an update may take, default 7200: a
#                          60-minute attempt, a 30-minute adoption check, and
#                          a margin
#        freesided_path    default Contents/Resources/freesided in
#                          ~/Applications/Freeside.app, or in
#                          /Applications/Freeside.app when only that exists
#        db_path           default ~/Library/Application Support/Freeside/
#                          daemon/freeside.db
#      The probe refuses a config that is not a private (0600) regular file,
#      and runs only a freesided that you or root own and nobody else can
#      write.
#   3. From the repository root, `scripts/daemon-liveness-probe.sh install`
#      copies this script into each job's own directory, writes both plists
#      in ~/Library/LaunchAgents/, loads both jobs, and checks that launchd
#      lists them. Labels: ai.freeside.liveness-probe and
#      ai.freeside.liveness-observer (prod), each with .dev added for dev.
#      The first install copies ntfy_url and ntfy_token into the observer's
#      own config, which later installs keep; it takes no other key. Rerun
#      install to repair either job, and after changing poll_interval or
#      updating the checkout. Install the app version that has `freesided
#      execution monitor` first, or the coverage alarm fires. A refused
#      config, either job's, stops install before it touches a job. If a job
#      fails, install names it, leaves the other running, and exits 1.
#   4. `scripts/daemon-liveness-probe.sh notify-test` sends one test notice
#      through each job's config. Confirm that both arrive.
#   5. `scripts/daemon-liveness-probe.sh uninstall` unloads both jobs and
#      removes their plists, installed copies, state, and heartbeats. It
#      keeps the configs and logs. If launchd cannot unload a loaded job, it
#      removes nothing and exits 1. Uninstall before installing an older
#      version of this script, which cannot read this one's state.
#   To see a real alert safely, give a dev-tier config a health_url on a port
#   nothing listens on (http://127.0.0.1:9/health) and install it with
#   --tier dev; the unreachable notice arrives after failure_count polls.
#
# Files, per tier, in "~/Library/Application Support/Freeside Liveness
# Probe/<tier>/" and "~/Library/Application Support/Freeside Liveness
# Observer/<tier>/", beside the daemon's state roots, never inside them:
# config, state (the alarm state), heartbeat (written when a scheduled poll
# completes), probe.log or observer.log, and the installed script.
#
# Limits: the reference install runs on the daemon's host as per-user
# agents, so both jobs stop with the host and at logout, as the daemon does.
# They cannot report a dead host, a logged-out session, or both jobs being
# removed. Neither can report anything while the ntfy service, the network,
# or the topic's token fails; notices wait for the next poll that gets
# through. health_url accepts another host for a probe on a second machine,
# but that setup is not built here. A refused config or state makes every
# poll of that job exit 2 without a heartbeat, so the other job alarms; the
# reason is in the log. Two refused configs are silent. `check` is portable, so cron or a systemd timer can
# call it, but only the LaunchAgents built here watch each other.
#
# The ntfy topic URL and token go to curl on standard input (--config -),
# never as arguments, which every process on the host can read through ps.
# Neither is ever printed or logged; a failed send is logged by HTTP status
# alone. curl runs with -q, so ~/.curlrc does not apply. What freesided
# prints is matched against its fixed status words and otherwise discarded.
#
# Bash 3.2 compatible (macOS /bin/bash, which the LaunchAgents run).
#
# Exit codes:
#   0  the command finished; for check, the poll ran, whatever the daemon's
#      state
#   1  a notice could not be sent, or a job could not be installed or
#      unloaded
#   2  usage or config error
set -euo pipefail
export LC_ALL=C

PROG=daemon-liveness-probe

usage() {
  echo "usage: $PROG <check|install|uninstall|notify-test> [--tier prod|dev]" >&2
  exit 2
}

die() { # <message>: config or usage error
  echo "$PROG: $1" >&2
  exit 2
}

log() { # <message>: one timestamped line on stdout, the agent's log
  printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$1"
}

RFC3339='[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})'
BEAT_PATTERN='[0-9]{1,12}-[0-9]{1,10}-[0-9]{1,5}'

# --- files -------------------------------------------------------------------

# private_file_ok <path>: succeeds when <path> is a regular file, not a
# symlink, with one link and no group or other permission bits, the rule
# daemon/internal/topicstore applies to the daemon's topic key.
private_file_ok() {
  local path=$1 meta mode links
  [[ -f "$path" && ! -L "$path" ]] || return 1
  if ! meta=$(stat -c '%a %h' -- "$path" 2>/dev/null); then
    meta=$(stat -f '%Lp %l' -- "$path") || return 1
  fi
  mode=${meta% *}
  links=${meta#* }
  [[ "$mode" =~ ^[0-7]+$ && "$links" == 1 ]] || return 1
  (((8#$mode & 8#077) == 0))
}

# read_keys <path> <prefix> <key>...: sets <prefix><key> for each key=value
# line; blank lines and # comments are skipped. An unknown key, a repeated
# key, or a malformed line fails, so a typo cannot silently fall back to a
# default. Values are assigned with printf -v, never evaluated. An error
# names the line number, never its text, which may hold the topic or token.
read_keys() {
  local path=$1 prefix=$2 line key value known k n=0 seen=' '
  shift 2
  while IFS= read -r line || [[ -n "$line" ]]; do
    n=$((n + 1))
    [[ -z "$line" || "$line" == \#* ]] && continue
    [[ "$line" == *=* ]] || { echo "$PROG: malformed line $n of $path" >&2; return 1; }
    key=${line%%=*}
    value=${line#*=}
    known=0
    for k in "$@"; do [[ "$key" == "$k" ]] && known=1; done
    if ((known == 0)); then
      echo "$PROG: unknown key on line $n of $path" >&2
      return 1
    fi
    if [[ "$seen" == *" $key "* ]]; then
      echo "$PROG: repeated key \"$key\" in $path" >&2
      return 1
    fi
    seen="$seen$key "
    printf -v "$prefix$key" '%s' "$value"
  done <"$path"
}

positive_int() { [[ "$1" =~ ^[1-9][0-9]{0,8}$ ]]; }

validate_delivery() {
  [[ "$C_ntfy_url" =~ ^https://[^[:space:]\"\\]+$ ]] || die "config ntfy_url must be an https URL"
  [[ -z "$C_ntfy_token" || "$C_ntfy_token" =~ ^[A-Za-z0-9._~+/=-]+$ ]] || die "config ntfy_token has characters a token cannot carry"
}

read_config() {
  [[ -e "$CONFIG" || -L "$CONFIG" ]] || die "no config at \"$CONFIG\"; see the setup steps in this script's header"
  private_file_ok "$CONFIG" || die "refusing config \"$CONFIG\": it must be a private (0600) regular file, not a symlink"
  C_ntfy_url='' C_ntfy_token=''
  read_keys "$CONFIG" C_ ntfy_url ntfy_token "$@" || exit 2
  validate_delivery
}

load_config() {
  local port=7331 app="$HOME/Applications/Freeside.app" key key_value
  [[ "$TIER" == prod ]] || port=7332
  [[ -e "$app" || ! -e /Applications/Freeside.app ]] || app=/Applications/Freeside.app
  C_health_url="http://127.0.0.1:$port/health"
  C_poll_interval=60 C_failure_count=3 C_restart_count=3 C_restart_window=600
  C_startup_grace=600 C_update_grace=7200 C_freesided_path="$app/Contents/Resources/freesided"
  C_db_path="$HOME/Library/Application Support/Freeside/daemon/freeside.db"
  read_config health_url poll_interval failure_count restart_count \
    restart_window startup_grace update_grace freesided_path db_path
  [[ "$C_health_url" =~ ^https?://[^[:space:]\"\\]+$ ]] || die "config health_url must be an http or https URL"
  for key in poll_interval failure_count restart_count restart_window startup_grace update_grace; do
    key_value="C_$key"
    positive_int "${!key_value}" || die "config $key must be a positive integer"
  done
  [[ "$C_freesided_path" == /* ]] || die "config freesided_path must be an absolute path"
  [[ "$C_db_path" == /* ]] || die "config db_path must be an absolute path"
}

checks_execution() {
  [[ "$TIER" == prod && "$C_health_url" =~ ^https?://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?(/|$) ]]
}

load_state() {
  local key name re
  for key in $STATE_KEYS; do
    case $key in
    started_at | changes | peer_beat) printf -v "S_$key" '%s' '' ;;
    *) printf -v "S_$key" '%s' 0 ;;
    esac
  done
  [[ -e "$STATE" || -L "$STATE" ]] || return 0
  private_file_ok "$STATE" || die "refusing state \"$STATE\": it must be a private regular file"
  # shellcheck disable=SC2086
  read_keys "$STATE" S_ $STATE_KEYS || exit 2
  for key in $STATE_KEYS; do
    name="S_$key"
    case $key in
    started_at) re="^($RFC3339)?$" ;;
    changes) re='^([0-9]{1,12}( [0-9]{1,12})*)?$' ;;
    peer_beat) re="^($BEAT_PATTERN)?$" ;;
    failures | *_count) re='^[0-9]{1,9}$' ;;
    *) re='^[01]$' ;;
    esac
    [[ "${!name}" =~ $re ]] || die "state \"$STATE\" is invalid; remove it to start over"
  done
}

replace_file() {
  local path=$1 tmp
  tmp=$(mktemp "$path.XXXXXX") || return 1
  if cat >"$tmp" && mv -f "$tmp" "$path"; then return 0; fi
  rm -f -- "$tmp"
  return 1
}

save_state() {
  local key name
  for key in $STATE_KEYS; do
    name="S_$key"
    printf '%s=%s\n' "$key" "${!name}"
  done | replace_file "$STATE"
}

# --- the alarm rules ---------------------------------------------------------

advance() {
  local now=$1 ok=$2 started_at=$3 t kept='' count=0
  if ((ok)); then
    S_failures=0
    if [[ -n "$S_started_at" && "$started_at" != "$S_started_at" ]]; then
      S_changes="${S_changes:+$S_changes }$now"
    fi
    S_started_at=$started_at
    ((S_unreachable == 0)) || DUE="$DUE recovered"
  else
    S_failures=$((S_failures + 1))
    ((S_unreachable == 1 || S_failures < C_failure_count)) || DUE="$DUE unreachable"
  fi
  for t in $S_changes; do
    # A clock stepped back past a change would otherwise keep it in the
    # window, and the crash-loop alarm could not re-arm.
    if ((t <= now && now - t < C_restart_window)); then
      kept="${kept:+$kept }$t"
      count=$((count + 1))
    fi
  done
  S_changes=$kept
  if ((count == 0)); then
    S_crash_loop=0
  elif ((S_crash_loop == 0 && count >= C_restart_count)); then
    S_crash_loop_owed=1
  fi
  ((S_crash_loop_owed == 0)) || DUE="$DUE crash_loop"
}

count_fault() {
  local name=$1 limit=$2 count="S_$1_count" down="S_$1_down"
  printf -v "$count" '%s' $((${!count} + 1))
  ((${!down} == 1 || ${!count} < limit)) || DUE="$DUE $name"
}

clear_fault() {
  local down="S_$1_down"
  forget_fault "$1"
  ((${!down} == 0)) || DUE="$DUE $1_cleared"
}

forget_fault() { printf -v "S_$1_count" '%s' 0; }

polls_in() { echo $((($1 + INTERVAL - 1) / INTERVAL)); }

grace_polls() {
  local polls
  polls=$(polls_in "$1")
  echo $((polls < C_failure_count ? C_failure_count : polls))
}

advance_execution() {
  local execution=$1 review=$2
  case $execution in
  available)
    clear_fault execution
    clear_fault startup
    clear_fault update
    ;;
  unavailable)
    count_fault execution "$C_failure_count"
    forget_fault startup
    forget_fault update
    ;;
  starting) count_fault startup "$(grace_polls "$C_startup_grace")" ;;
  updating)
    forget_fault startup
    count_fault update "$(grace_polls "$C_update_grace")"
    ;;
  stopped)
    forget_fault execution
    forget_fault startup
    forget_fault update
    ;;
  esac
  case $review/$execution in
  available/available | available/unknown) clear_fault review ;;
  blocked/available | blocked/unavailable | blocked/unknown) count_fault review "$C_failure_count" ;;
  available/* | */stopped) forget_fault review ;;
  esac
  if [[ "$execution/$review" == stopped/unknown ]]; then
    forget_fault coverage
  elif [[ "$execution" == unknown || "$review" == unknown ]]; then
    count_fault coverage "$C_failure_count"
  else
    clear_fault coverage
  fi
}

advance_peer() {
  local beat=$1
  if [[ -n "$beat" && "$beat" != "$S_peer_beat" ]]; then
    S_peer_beat=$beat
    clear_fault peer
  else
    count_fault peer "$(polls_in $((3 * INTERVAL + 180)))"
  fi
}

# --- I/O ---------------------------------------------------------------------

# poll <body-file>: fetches the health URL once; sets POLL_OK and
# POLL_STARTED_AT, and POLL_WHY on failure. The body is trusted for nothing
# beyond the two checks: started_at is only compared and stored, and it
# must match the RFC 3339 pattern before either.
poll() {
  local body_file=$1 code body re
  POLL_OK=0 POLL_STARTED_AT='' POLL_WHY=''
  if ! code=$(curl -q --silent --proto =http,https --max-time 10 \
    --max-filesize 65536 --output "$body_file" --write-out '%{http_code}' \
    "$C_health_url" 2>/dev/null); then
    POLL_WHY="no answer"
    return 0
  fi
  if [[ "$code" != 200 ]]; then
    POLL_WHY="http $code"
    return 0
  fi
  body=$(head -c 65536 "$body_file")
  re='"status"[[:space:]]*:[[:space:]]*"ok"'
  if ! [[ "$body" =~ $re ]]; then
    POLL_WHY="body lacks status ok"
    return 0
  fi
  re="\"started_at\"[[:space:]]*:[[:space:]]*\"($RFC3339)\""
  if ! [[ "$body" =~ $re ]]; then
    POLL_WHY="body lacks a well-formed started_at"
    return 0
  fi
  POLL_OK=1
  POLL_STARTED_AT=${BASH_REMATCH[1]}
}

trusted_executable() {
  local path=$1 meta mode owner
  [[ -f "$path" && ! -L "$path" && -x "$path" ]] || return 1
  if ! meta=$(stat -c '%a %u' -- "$path" 2>/dev/null); then
    meta=$(stat -f '%Lp %u' -- "$path" 2>/dev/null) || return 1
  fi
  mode=${meta% *}
  owner=${meta#* }
  [[ "$mode" =~ ^[0-7]+$ && ("$owner" == 0 || "$owner" == "$(id -u)") ]] || return 1
  (((8#$mode & 8#022) == 0))
}

DIAGNOSTIC_TENTHS=150

ask_execution() {
  local answer_file=$1 pid tenths=0 answer
  local re='^freeside-execution-monitor-v1 (available|starting|updating|stopped|unavailable|unknown) (available|blocked|not_checked|unknown)$'
  EXECUTION=unknown REVIEW=unknown ASK_WHY=''
  if ! trusted_executable "$C_freesided_path"; then
    ASK_WHY="no trusted freesided"
    return 0
  fi
  "$C_freesided_path" execution monitor -db "$C_db_path" \
    </dev/null >"$answer_file" 2>/dev/null &
  pid=$!
  while kill -0 "$pid" 2>/dev/null; do
    if ((tenths >= DIAGNOSTIC_TENTHS)); then
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      ASK_WHY="no answer in time"
      return 0
    fi
    sleep 0.1
    tenths=$((tenths + 1))
  done
  if ! wait "$pid" 2>/dev/null; then
    ASK_WHY="freesided refused"
    return 0
  fi
  answer=$(head -c 256 "$answer_file" | tr -d '\0')
  if ! [[ "$answer" =~ $re ]]; then
    ASK_WHY="unexpected answer"
    return 0
  fi
  EXECUTION=${BASH_REMATCH[1]} REVIEW=${BASH_REMATCH[2]}
}

read_beat() {
  local beat
  beat=$(head -c 64 "$1" 2>/dev/null | tr -d '\0') || beat=''
  [[ "$beat" =~ ^$BEAT_PATTERN$ ]] || beat=''
  printf '%s' "$beat"
}

write_beat() {
  printf '%s-%s-%s\n' "$(date +%s)" "$$" "$RANDOM" | replace_file "$HEARTBEAT"
}

# send <message> <priority>: posts one notice; succeeds only when ntfy
# answers 2xx. The URL and token reach curl on standard input.
send() {
  local message=$1 priority=$2 code
  if ! code=$(
    {
      printf 'url = "%s"\n' "$C_ntfy_url"
      if [[ -n "$C_ntfy_token" ]]; then
        printf 'header = "Authorization: Bearer %s"\n' "$C_ntfy_token"
      fi
    } | curl -q --silent --proto =https --max-time 20 --output /dev/null \
      --write-out '%{http_code}' --header "Title: Freeside $TIER" \
      --header "Priority: $priority" --data-binary "$message" \
      --config - 2>/dev/null
  ); then
    log "ntfy send failed: no answer"
    return 1
  fi
  if [[ "$code" != 2?? ]]; then
    log "ntfy send failed: http $code"
    return 1
  fi
}

condition_notice() {
  local name=$1 fault=$2 cleared=$3
  if [[ "$name" == *_cleared ]]; then
    send "Freeside $TIER $cleared" default || return 1
    printf -v "S_${name%_cleared}_down" '%s' 0
  else
    send "Freeside $TIER $fault" high || return 1
    printf -v "S_${name}_down" '%s' 1
  fi
}

notice() {
  case $1 in
  unreachable)
    send "Freeside $TIER daemon unreachable" high || return 1
    S_unreachable=1
    ;;
  recovered)
    send "Freeside $TIER daemon reachable again" default || return 1
    S_unreachable=0
    ;;
  crash_loop)
    send "Freeside $TIER daemon crash-looping" high || return 1
    S_crash_loop=1 S_crash_loop_owed=0
    ;;
  execution*) condition_notice "$1" "execution unavailable" "execution available again" || return 1 ;;
  startup*) condition_notice "$1" "startup stuck" "startup finished" || return 1 ;;
  update*) condition_notice "$1" "update stuck" "update finished" || return 1 ;;
  review*) condition_notice "$1" "required review blocked" "required review can start again" || return 1 ;;
  coverage*) condition_notice "$1" "execution checks incomplete" "execution checks complete again" || return 1 ;;
  peer*) condition_notice "$1" "liveness $PEER not reporting" "liveness $PEER reporting again" || return 1 ;;
  esac
  log "sent $1 notice"
}

open_state() {
  if (load_state); then
    load_state
    if save_state; then return 0; fi
  fi
  log "cannot keep the alarm state"
  if (($(date +%s) % 3600 < 2 * INTERVAL)); then
    send "Freeside $TIER liveness $JOB cannot keep its state" high || true
  fi
  exit 2
}

deliver_due() {
  local name failed=0
  save_state || return 1
  for name in $DUE; do
    if ! notice "$name" || ! save_state; then failed=1; fi
  done
  return "$failed"
}

cmd_check() {
  use_job probe
  load_config
  INTERVAL=${INTERVAL:-$C_poll_interval}
  open_state
  DUE=''
  SCRATCH=$(mktemp "$JOB_DIR/body.XXXXXX")
  trap 'rm -f -- "$SCRATCH"' EXIT
  poll "$SCRATCH"
  if ((POLL_OK)) && checks_execution; then
    ask_execution "$SCRATCH"
    [[ -z "$ASK_WHY" ]] || log "execution check failed: $ASK_WHY"
    [[ "$EXECUTION" == available && ("$REVIEW" == available || "$REVIEW" == not_checked) ]] ||
      log "execution $EXECUTION, review $REVIEW"
    advance_execution "$EXECUTION" "$REVIEW"
  fi
  ((POLL_OK)) || log "poll failed: $POLL_WHY"
  advance "$(date +%s)" "$POLL_OK" "$POLL_STARTED_AT"
  ((SCHEDULED == 0)) || advance_peer "$(read_beat "$PEER_HEARTBEAT")"
  deliver_due || return 1
  ((SCHEDULED == 0)) || write_beat
}

cmd_observe() {
  local failed=0
  ((SCHEDULED)) || usage
  use_job observer
  read_config
  open_state
  DUE=''
  advance_peer "$(read_beat "$PEER_HEARTBEAT")"
  deliver_due || failed=1
  write_beat
  return "$failed"
}

cmd_notify_test() {
  use_job probe
  load_config
  send "Freeside $TIER liveness probe test notice" default || return 1
  echo "sent a test notice"
  use_job observer
  [[ -e "$CONFIG" || -L "$CONFIG" ]] || return 0
  read_config
  send "Freeside $TIER liveness observer test notice" default || return 1
  echo "sent a test notice through the observer's config"
}

xml_escape() {
  local s=$1
  s=${s//&/&amp;}
  s=${s//</&lt;}
  s=${s//>/&gt;}
  printf '%s' "$s"
}

prepare_observer_config() {
  local url=$C_ntfy_url token=$C_ntfy_token
  use_job observer
  if [[ -e "$CONFIG" || -L "$CONFIG" ]]; then
    read_config
    [[ "$C_ntfy_url" == "$url" && "$C_ntfy_token" == "$token" ]] ||
      echo "kept the observer's own ntfy settings, which differ from the probe's: $CONFIG"
    return 0
  fi
  mkdir -p "$JOB_DIR"
  {
    printf 'ntfy_url=%s\n' "$url"
    [[ -z "$token" ]] || printf 'ntfy_token=%s\n' "$token"
  } | replace_file "$CONFIG"
}

job_plist() {
  cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$LABEL</string>
	<key>ProgramArguments</key>
	<array>
		<string>/bin/bash</string>
		<string>$(xml_escape "$INSTALLED")</string>
		<string>$JOB_COMMAND</string>
		<string>--tier</string>
		<string>$TIER</string>
		<string>--interval</string>
		<string>$INTERVAL</string>
	</array>
	<key>StartInterval</key>
	<integer>$INTERVAL</integer>
	<key>RunAtLoad</key>
	<true/>
	<key>StandardOutPath</key>
	<string>$(xml_escape "$LOG")</string>
	<key>StandardErrorPath</key>
	<string>$(xml_escape "$LOG")</string>
</dict>
</plist>
EOF
}

place_file() {
  local tmp=$1 mode=$2 path=$3
  if chmod "$mode" "$tmp" && mv -f "$tmp" "$path"; then return 0; fi
  rm -f -- "$tmp"
  return 1
}

write_job_files() {
  local tmp
  tmp=$(mktemp "$JOB_DIR/install.XXXXXX") || return 1
  cp -- "$0" "$tmp" || { rm -f -- "$tmp"; return 1; }
  place_file "$tmp" 700 "$INSTALLED" || return 1
  mkdir -p "$PLIST_DIR" || return 1
  tmp=$(mktemp "$PLIST_DIR/.$LABEL.XXXXXX") || return 1
  job_plist >"$tmp" || { rm -f -- "$tmp"; return 1; }
  place_file "$tmp" 644 "$PLIST"
}

restart_peer_count() {
  if (load_state) >/dev/null 2>&1; then
    load_state
    forget_fault peer
    save_state
    return
  fi
  rm -f -- "$STATE" && echo "removed the unreadable alarm state of $LABEL"
}

job_loaded() { launchctl print "gui/$(id -u)/$LABEL" >/dev/null 2>&1; }

reload_job() {
  local uid attempt
  uid=$(id -u)
  launchctl bootout "gui/$uid/$LABEL" >/dev/null 2>&1 || true
  restart_peer_count || echo "$PROG: could not reset the alarm state of $LABEL" >&2
  for attempt in 1 2 3; do
    if launchctl bootstrap "gui/$uid" "$PLIST" && job_loaded; then return 0; fi
    ((attempt == 3)) || sleep 1
  done
  echo "$PROG: launchctl bootstrap failed for $LABEL" >&2
  return 1
}

install_job() {
  if ! write_job_files; then
    echo "$PROG: could not write the files of $LABEL" >&2
    return 1
  fi
  reload_job || return 1
  echo "installed $LABEL, polling every ${INTERVAL}s; log: $LOG"
}

report_jobs() {
  local job
  for job in probe observer; do
    use_job "$job"
    if job_loaded; then echo "$LABEL is loaded"; else echo "$LABEL is NOT loaded"; fi
  done
}

cmd_install() {
  local job failed=0
  use_job probe
  load_config
  command -v launchctl >/dev/null || die "launchctl not found; install is for macOS"
  INTERVAL=$C_poll_interval
  prepare_observer_config
  for job in probe observer; do
    use_job "$job"
    install_job || failed=1
  done
  if checks_execution; then
    echo "$TIER watches liveness, execution, and required review"
  else
    echo "$TIER watches liveness only"
  fi
  ((failed == 0)) && return 0
  echo "$PROG: the install is incomplete; fix the cause and rerun it" >&2
  report_jobs >&2
  return 1
}

unload_job() {
  if ! launchctl bootout "gui/$(id -u)/$LABEL" >/dev/null 2>&1; then
    if job_loaded; then
      echo "$PROG: launchctl bootout failed for $LABEL; kept all files" >&2
      return 1
    fi
    echo "$LABEL was not loaded"
  fi
}

cmd_uninstall() {
  local job
  command -v launchctl >/dev/null || die "launchctl not found; uninstall is for macOS"
  for job in observer probe; do
    use_job "$job"
    unload_job || {
      report_jobs >&2
      return 1
    }
  done
  for job in observer probe; do
    use_job "$job"
    rm -f -- "$PLIST" "$INSTALLED" "$STATE" "$HEARTBEAT"
    echo "uninstalled $LABEL; kept $CONFIG"
  done
}

# --- main --------------------------------------------------------------------

(($# >= 1)) || usage
COMMAND=$1
shift
TIER=prod
INTERVAL='' SCHEDULED=0
while (($# > 0)); do
  case $1 in
  --tier)
    (($# >= 2)) || usage
    TIER=$2
    shift 2
    ;;
  --interval)
    if (($# < 2)) || ! positive_int "$2"; then usage; fi
    INTERVAL=$2 SCHEDULED=1
    shift 2
    ;;
  *) usage ;;
  esac
done
[[ "$TIER" == prod || "$TIER" == dev ]] || usage
[[ -n "${HOME:-}" ]] || die "HOME is not set"

PLIST_DIR="$HOME/Library/LaunchAgents"
PEER_KEYS='peer_beat peer_count peer_down'

job_dir() { printf '%s' "$HOME/Library/Application Support/Freeside Liveness $1/$TIER"; }

use_job() {
  JOB=$1
  case $1 in
  probe)
    JOB_DIR=$(job_dir Probe)
    JOB_COMMAND=check PEER=observer PEER_HEARTBEAT="$(job_dir Observer)/heartbeat"
    STATE_KEYS="failures unreachable started_at changes crash_loop crash_loop_owed"
    STATE_KEYS="$STATE_KEYS execution_count execution_down startup_count startup_down"
    STATE_KEYS="$STATE_KEYS update_count update_down"
    STATE_KEYS="$STATE_KEYS review_count review_down coverage_count coverage_down $PEER_KEYS"
    ;;
  observer)
    JOB_DIR=$(job_dir Observer)
    JOB_COMMAND=observe PEER=probe PEER_HEARTBEAT="$(job_dir Probe)/heartbeat"
    STATE_KEYS=$PEER_KEYS
    ;;
  esac
  LABEL=ai.freeside.liveness-$1
  [[ "$TIER" == prod ]] || LABEL=$LABEL.dev
  LOG="$JOB_DIR/$1.log"
  CONFIG="$JOB_DIR/config"
  STATE="$JOB_DIR/state"
  HEARTBEAT="$JOB_DIR/heartbeat"
  INSTALLED="$JOB_DIR/$PROG.sh"
  PLIST="$PLIST_DIR/$LABEL.plist"
}

umask 077

case $COMMAND in
check) cmd_check ;;
observe) cmd_observe ;;
install) cmd_install ;;
uninstall) cmd_uninstall ;;
notify-test) cmd_notify_test ;;
*) usage ;;
esac
