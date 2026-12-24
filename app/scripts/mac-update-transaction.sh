#!/usr/bin/env bash
# mac-update-transaction.sh — the one local update transaction for a Freeside
# Mac install (issues #444, #3106, #3107, #3108, #2939): database check, drain,
# checkpoint, swap, relaunch, verified reopen, and recovery.
#
# Usage: source it, then call configure_update_transaction. Its callers are
# install-mac-app.sh, which builds and signs the app from a checkout, and
# freeside-update, which verifies and installs a published release. It must
# stay compatible with macOS's bash 3.2, because freeside-update runs without
# a checkout or build tools.
#
# A caller defines:
#   die <message>                   print the message and exit 1
#   verify_installed_app <app>      die unless the app at the destination is the
#                                   one this run meant to install
#   print_stuck_drain_recovery      how to recover a drain that looks stuck
# and may override these hooks, which do nothing here:
#   note_phase <phase>              draining, drained, checkpointing, replacing,
#                                   restarting, or restoring
#   note_outcome <outcome>          installed, serving, still_checking,
#                                   not_serving, not_executing, stopped,
#                                   database_restored, undone, new_build_kept
#   drain_wait_tick <readiness> <stuck>   once per drain poll
#
# A source install's LaunchAgent names its listen address. A release install's
# is sealed and starts `FreesideMac daemon exec`, which reads the address from
# the app's FreesideDaemonListen preference; installed_listen_address reads
# either. A listen address is loopback or a Tailscale IPv4 address
# (100.64.0.0/10) at port 7331, because the iOS app permits cleartext HTTP only
# to that range.
#
# What its steps guarantee:
#   - Nothing running is touched until the new daemon has checked a copy of the
#     tier's database (#3107). When a changed prod daemon replaces one that
#     reports it executes, the check also requires every active trust profile
#     to approve the reviewer configuration the new build would compose
#     (`-require-review-approval`, #4946), with or without a forced drain,
#     because without that approval the new daemon serves without executing and
#     the comparison after the swap can tell only once the drain has lifted.
#     The running daemon's status is read before the check, and again before
#     the drain when it didn't report executing then; the reviewer check runs
#     at that point if it does now. A release with the same daemon bytes reads
#     it only there, since an unchanged daemon keeps running.
#   - A changed, running daemon is drained, never stopped, before the swap. The
#     new bundle's freesided sends every drain request. A failure or interrupt
#     before the new app verifies cancels only this run's drain and puts back
#     the registration marker it deleted.
#   - The checkpoint is taken as late as possible before the swap, and records
#     CHECKPOINT_VERSION=2, NEW_DAEMON_BUILD (the signed replacement binary's
#     sha256), REQUIRE_EXECUTION, and DATABASE_PATH so the replacement and
#     interrupted recovery agree. Under its exclusive database lock before any
#     migration or mutation, the replacement seals a final old-schema copy
#     (<checkpoint>/final.db + final.env) covering every late write the old
#     daemon acknowledged after the initial snapshot. <checkpoint>/swapped is
#     written just before the old app moves aside and deleted first, so a
#     leftover checkpoint without it is discarded, never resumed.
#     <checkpoint>/freeside.db goes once undo-update has restored or preserved
#     the database. The directory holds credentials.
#   - For a v2 checkpointed update, the replacement delays serving, pairing,
#     background work, and lifting the drain until its startup checks pass and
#     (when REQUIRE_EXECUTION=true) an executing driver is composed. Pending or
#     unreadable status never establishes success, and logs or process IDs
#     never authorize or skip undo. Only a successful `freesided undo-update`
#     permits putting the previous app back after the swap: it restores the
#     sealed pre-migration copy (carrying over unresolved janitor mint holds)
#     or preserves an untouched live database, and refuses (exit 3) once the
#     new build lifted the drain, in which case the new build stays. Legacy v1
#     checkpoints without CHECKPOINT_VERSION keep their existing resume rules.
#   - A destination is removed only when its inode is the staged bundle's. The
#     checkpoint records the previous app's inode, because two releases can
#     carry daemons with the same FreesideDaemonDigest.
#   - A crash-recovery promotion leaves a guard directory that is never removed,
#     so every later run verifies the canonical app again. Renames onto a path
#     that must be free use RENAME_EXCL, because `mv` would nest.
#   - A signal handler exits, because bash would otherwise resume the script.

# shellcheck disable=SC2034 # callers read these
configure_update_transaction() {
    transaction_name=$1
    target=$2
    destination=$3
    bundle_id=$4
    daemon_label=$5
    daemon_state_dir=$6
    retry_action=$7
    retry_sentence=$8

    install_dir=$(dirname "$destination")
    superseded="$destination.install-superseded"
    rejected="$destination.install-rejected"
    recovery_guard="$destination.install-recovery-guard"
    staged="$destination.install-staging"
    staged_inode=""
    db_path="$daemon_state_dir/freeside.db"
    stderr_path="$daemon_state_dir/freesided.log"
    checkpoint_dir="$daemon_state_dir/update-checkpoint"
    running_pattern="^$(printf '%s' "$destination" |
        sed 's/[][\\.^$*+?(){}|]/\\&/g')/Contents/MacOS/FreesideMac( |\$)"
    registration_marker=FreesideLaunchAgentRegistrationCurrent
    checkpoint_taken=false
    marker_recorded=false
    marker_was_set=false
    drain_requested=false
    drain_error=""
    drain_stuck_after=600
    old_daemon_executes=false
    review_approval_checked=false
    daemon_unchanged=false
    update_lift_seen=false
    checkpoint_format=""
    checkpoint_require_execution=false
    bundled_daemon=""
    new_daemon_digest=""

    reopen_timeout=${FREESIDE_MAC_REOPEN_TIMEOUT:-300}
    [[ "$reopen_timeout" =~ ^[1-9][0-9]*$ ]] ||
        die "FREESIDE_MAC_REOPEN_TIMEOUT must be a positive number of seconds: $reopen_timeout"
}

select_new_app() {
    new_app=$1
    new_daemon_digest=$2
    drain_error=$3
    bundled_daemon="$new_app/Contents/Resources/freesided"
    launch_agent_plist="$new_app/Contents/Library/LaunchAgents/$daemon_label.plist"
    installed_daemon="$destination/Contents/Resources/freesided"
    installed_launch_agent="$destination/Contents/Library/LaunchAgents/$daemon_label.plist"
}

note_phase() { :; }
note_outcome() { :; }
drain_wait_tick() { :; }

valid_prod_listen() {
    [[ "$1" == 127.0.0.1:7331 ]] && return 0
    [[ "$1" =~ ^100\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2}):7331$ ]] || return 1
    ((BASH_REMATCH[1] >= 64 && BASH_REMATCH[1] <= 127 && BASH_REMATCH[2] <= 255 && BASH_REMATCH[3] <= 255))
}

installed_listen_address() {
    local agent="$destination/Contents/Library/LaunchAgents/$daemon_label.plist"
    [[ -f "$agent" ]] || return 0
    case "$(plist_value "$agent" ProgramArguments.2)" in
    exec) defaults read "$bundle_id" FreesideDaemonListen 2>/dev/null || true ;;
    *)
        [[ "$(plist_value "$agent" ProgramArguments.7)" != -listen ]] ||
            plist_value "$agent" ProgramArguments.8 || true
        ;;
    esac
}

rename_exclusively() {
    swift -e 'import Darwin
guard CommandLine.arguments.count == 3 else { exit(64) }
let result = CommandLine.arguments[1].withCString { source in
    CommandLine.arguments[2].withCString { target in
        renamex_np(source, target, UInt32(RENAME_EXCL))
    }
}
if result != 0 {
    perror("renamex_np")
    exit(1)
}' "$1" "$2"
}

recovery_validation_error=""
recovery_app_is_valid() {
    local candidate=$1
    recovery_validation_error=""
    if [[ ! -d "$candidate" || -L "$candidate" ]]; then
        recovery_validation_error="a non-bundle recovery object"
        return 1
    fi

    local recovered_id
    recovered_id="$(plutil -extract CFBundleIdentifier raw -o - \
        "$candidate/Contents/Info.plist" 2>/dev/null || true)"
    if [[ "$recovered_id" != "$bundle_id" ]]; then
        recovery_validation_error="bundle id '${recovered_id:-unknown}', not $bundle_id"
        return 1
    fi
    if ! codesign --verify --strict "$candidate"; then
        recovery_validation_error="an app that failed signature verification"
        return 1
    fi
}

restore_interrupted_install() {
    local guarded=false
    if [[ -e "$recovery_guard" || -L "$recovery_guard" ]]; then
        if [[ ! -d "$recovery_guard" || -L "$recovery_guard" ]]; then
            die "the recovery guard at $recovery_guard is not a directory.
  It was preserved; inspect it before retrying."
        fi
        guarded=true
    fi

    if [[ "$guarded" == true && ! -e "$superseded" && ! -L "$superseded" ]]; then
        if [[ ! -e "$destination" && ! -L "$destination" ]]; then
            echo "$transaction_name: recovery guard has no app to validate;" >&2
            echo "  proceeding with a fresh install and retaining $recovery_guard" >&2
            return 0
        fi
        if recovery_app_is_valid "$destination"; then
            echo "$transaction_name: validated the recovery-guarded app" >&2
            return 0
        fi

        local guarded_error
        guarded_error=$recovery_validation_error
        if [[ -e "$rejected" || -L "$rejected" ]]; then
            die "a guarded recovery left $guarded_error at $destination,
  but $rejected is already occupied. Both entries and $recovery_guard were
  preserved; inspect them before retrying."
        fi
        rename_exclusively "$destination" "$rejected" ||
            die "a guarded recovery left $guarded_error at $destination,
  and it could not be preserved at $rejected. The recovery guard remains;
  inspect both paths before retrying."
        die "a guarded recovery left $guarded_error at $destination.
  It was preserved at $rejected; no verified recovery app remains at the known
  path. The guard remains at $recovery_guard so any new canonical entry is
  re-gated; inspect the install directory before retrying."
    fi

    [[ -e "$superseded" || -L "$superseded" ]] || return 0

    if [[ -e "$destination" || -L "$destination" ]]; then
        if recovery_app_is_valid "$destination"; then
            return 0
        fi
        local destination_error
        destination_error=$recovery_validation_error

        if ! recovery_app_is_valid "$superseded"; then
            die "an interrupted install left $destination_error at
  $destination and $recovery_validation_error at $superseded. Both were
  preserved; inspect them and move one aside before retrying."
        fi
        if [[ -e "$rejected" || -L "$rejected" ]]; then
            die "an interrupted install left $destination_error at
  $destination, but $rejected is already occupied. The verified recovery app
  remains at $superseded; inspect all three paths before retrying."
        fi

        rename_exclusively "$destination" "$rejected" ||
            die "could not preserve the untrusted interrupted install at
  $rejected. The verified recovery app remains at $superseded; inspect both
  paths before retrying."
        echo "$transaction_name: preserved an untrusted interrupted install at" >&2
        echo "  $rejected" >&2
    fi

    if ! recovery_app_is_valid "$superseded"; then
        die "an interrupted install left $recovery_validation_error at
  $superseded. It was preserved; inspect it and move it aside before retrying."
    fi

    [[ ! -e "$destination" && ! -L "$destination" ]] ||
        die "something else appeared at $destination while the recovery app was
  being verified. The recovery app remains at $superseded; move the other entry
  aside, then move the recovery app back manually."

    if [[ "$guarded" == false ]]; then
        mkdir "$recovery_guard" ||
            die "could not create the recovery guard at $recovery_guard.
  The recovery app remains at $superseded; inspect the guard path before
  retrying."
    fi
    rename_exclusively "$superseded" "$destination" ||
        die "could not restore the interrupted install. The recovery app remains
  at $superseded and the guard remains at $recovery_guard; retrying will
  re-gate both paths."

    if ! recovery_app_is_valid "$destination"; then
        local moved_error
        moved_error=$recovery_validation_error
        if rename_exclusively "$destination" "$superseded"; then
            die "the recovery app changed while it was being restored: $moved_error.
  The moved object was returned to $superseded; inspect it before retrying."
        fi
        die "the recovery app changed while it was being restored: $moved_error.
  It could not be returned because another entry occupies $superseded; inspect
  both $destination and $superseded before retrying."
    fi
    echo "$transaction_name: restored an install interrupted before replacement" >&2
}

checkpoint_value() {
    sed -n "s/^$1=//p" "$checkpoint_dir/update.env" 2>/dev/null || true
}

checkpoint_has_key() {
    grep -q "^$1=" "$checkpoint_dir/update.env" 2>/dev/null
}

is_hex_sha256() {
    [[ "$1" =~ ^[0-9a-fA-F]{64}$ ]]
}

load_checkpoint_metadata() {
    local reason=$1 version sha digest build req_exec recorded_db
    checkpoint_format=""
    checkpoint_require_execution=false
    [[ -f "$checkpoint_dir/update.env" && ! -L "$checkpoint_dir/update.env" ]] ||
        die "$reason, but the update checkpoint at $checkpoint_dir is incomplete (missing update.env),
  so nothing was undone. Inspect it before retrying."
    awk '
        { sub(/\r$/, "") }
        /^$/ { next }
        !/^[A-Z0-9_]+=/ { exit 1 }
        {
            key = substr($0, 1, index($0, "=") - 1)
            if (seen[key]++) exit 1
        }
    ' "$checkpoint_dir/update.env" ||
        die "$reason, but the update checkpoint at $checkpoint_dir has malformed update.env,
  so nothing was undone. Inspect it before retrying."
    sha=$(checkpoint_value CHECKPOINT_SHA256)
    digest=$(checkpoint_value NEW_DAEMON_DIGEST)
    is_hex_sha256 "$sha" ||
        die "$reason, but the update checkpoint at $checkpoint_dir has an invalid CHECKPOINT_SHA256,
  so nothing was undone. Inspect it before retrying."
    is_hex_sha256 "$digest" ||
        die "$reason, but the update checkpoint at $checkpoint_dir has an invalid NEW_DAEMON_DIGEST,
  so nothing was undone. Inspect it before retrying."
    if ! checkpoint_has_key CHECKPOINT_VERSION &&
        ! checkpoint_has_key NEW_DAEMON_BUILD &&
        ! checkpoint_has_key REQUIRE_EXECUTION &&
        ! checkpoint_has_key DATABASE_PATH; then
        checkpoint_format=legacy
        checkpoint_require_execution=false
        return 0
    fi
    version=$(checkpoint_value CHECKPOINT_VERSION)
    build=$(checkpoint_value NEW_DAEMON_BUILD)
    req_exec=$(checkpoint_value REQUIRE_EXECUTION)
    recorded_db=$(checkpoint_value DATABASE_PATH)
    [[ "$version" == 2 ]] ||
        die "$reason, but the update checkpoint at $checkpoint_dir has unsupported CHECKPOINT_VERSION '${version:-empty}',
  so nothing was undone. Inspect it before retrying."
    if ! [[ "$build" == sha256:* ]] || ! is_hex_sha256 "${build#sha256:}"; then
        die "$reason, but the update checkpoint at $checkpoint_dir has an invalid NEW_DAEMON_BUILD,
  so nothing was undone. Inspect it before retrying."
    fi
    [[ "$req_exec" == true || "$req_exec" == false ]] ||
        die "$reason, but the update checkpoint at $checkpoint_dir has an invalid REQUIRE_EXECUTION '${req_exec:-empty}',
  so nothing was undone. Inspect it before retrying."
    [[ -n "$recorded_db" && "$recorded_db" == "$db_path" ]] ||
        die "$reason, but the update checkpoint at $checkpoint_dir targets '${recorded_db:-empty}' instead of $db_path,
  so nothing was undone. Inspect it before retrying."
    checkpoint_format=v2
    checkpoint_require_execution=$req_exec
}

daemon_log_size() {
    if [[ -e "$stderr_path" ]]; then
        wc -c <"$stderr_path" | tr -d '[:space:]'
    else
        echo 0
    fi
}

discard_checkpoint() {
    rm -f "$checkpoint_dir/swapped"
    rm -rf "$checkpoint_dir"
}

take_update_checkpoint() {
    local sha new_build log_size previous_inode
    log_size=$(daemon_log_size 2>/dev/null) || log_size=unreadable
    [[ ! -e "$db_path.update-failed" && ! -L "$db_path.update-failed" ]] ||
        die "an earlier undo left $db_path.update-failed. It holds credentials;
  inspect it and remove it before updating."
    [[ ! -e "$db_path.update-restore" && ! -L "$db_path.update-restore" ]] ||
        die "an earlier undo left $db_path.update-restore. It holds credentials;
  inspect it and remove it before updating."
    rm -rf "$checkpoint_dir"
    mkdir -m 700 "$checkpoint_dir" || die "could not create $checkpoint_dir"
    if ! "$bundled_daemon" snapshot -db "$db_path" "$checkpoint_dir/freeside.db" >/dev/null ||
        ! chmod 600 "$checkpoint_dir/freeside.db" ||
        ! sha=$(shasum -a 256 "$checkpoint_dir/freeside.db" | awk '{ print $1 }') ||
        ! cp "$bundled_daemon" "$checkpoint_dir/freesided" ||
        ! new_build=$(shasum -a 256 "$checkpoint_dir/freesided" | awk '{ print "sha256:" $1 }') ||
        ! previous_inode=$(stat -f %i "$destination") ||
        ! printf 'CHECKPOINT_VERSION=2\nCHECKPOINT_SHA256=%s\nNEW_DAEMON_DIGEST=%s\nNEW_DAEMON_BUILD=%s\nREQUIRE_EXECUTION=%s\nCHECKPOINT_TAKEN_AT=%s\nLOG_SIZE=%s\nPREVIOUS_APP_INODE=%s\nDATABASE_PATH=%s\n' \
            "$sha" "$new_daemon_digest" "$new_build" "$old_daemon_executes" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$log_size" "$previous_inode" "$db_path" \
            >"$checkpoint_dir/update.env.tmp" ||
        ! chmod 600 "$checkpoint_dir/update.env.tmp" ||
        ! mv "$checkpoint_dir/update.env.tmp" "$checkpoint_dir/update.env"; then
        rm -rf "$checkpoint_dir"
        die "could not checkpoint the $target database, so nothing was replaced"
    fi
    checkpoint_taken=true
    echo "$transaction_name: checkpointed the $target database in $checkpoint_dir"
}

quit_running_app() {
    pgrep -f "$running_pattern" >/dev/null 2>&1 || return 0
    echo "$transaction_name: quitting the running installed app"
    pkill -f "$running_pattern" || true
    for _ in $(seq 20); do
        pgrep -f "$running_pattern" >/dev/null 2>&1 || break
        sleep 0.5
    done
    if pgrep -f "$running_pattern" >/dev/null 2>&1; then
        die "the installed app is still running; quit it and re-run"
    fi
}

app_daemon() {
    "$destination/Contents/MacOS/FreesideMac" daemon "$1" --timeout 60
}

new_daemon_reopened() {
    local daemon_bin=$1 readiness
    readiness=$("$daemon_bin" drain -db "$db_path" -status 2>/dev/null) || return 1
    [[ "$(jq -r 'if type == "object" and has("drain") then .drain == null else false end' \
        <<<"$readiness" 2>/dev/null)" == true ]]
}

daemon_checking() {
    local daemon_bin=$1 status
    status=$("$daemon_bin" execution status -db "$db_path" 2>/dev/null) || return 1
    [[ "$(jq -r 'if type == "object" and has("checking") and (.checking | type == "boolean") then .checking else true end' \
        <<<"$status" 2>/dev/null)" != false ]]
}

daemon_execution_state() {
    local daemon_bin=$1 status
    status=$("$daemon_bin" execution status -db "$db_path" 2>/dev/null) || {
        echo unreadable
        return 0
    }
    jq -r 'if type != "object" or (has("checking") | not) or (.checking | type != "boolean") then "unreadable"
        elif .checking == true then "checking"
        elif .executes == true then "ready"
        elif .executes == false then "not_executing"
        else "unreadable" end' <<<"$status" 2>/dev/null || echo unreadable
}

readonly poll_fast_window=5
readonly poll_fast_interval=0.5
readonly poll_slow_interval=5

sleep_poll_interval() {
    local started_at=$1 now=$2 deadline=${3:-} elapsed remaining interval
    elapsed=$((now - started_at))
    ((elapsed >= 0)) || elapsed=0
    if [[ -n "$deadline" ]]; then
        remaining=$((deadline - now))
        ((remaining > 0)) || return 1
        if ((elapsed < poll_fast_window)); then
            interval=$poll_fast_interval
        elif ((remaining < poll_slow_interval)); then
            interval=$remaining
        else
            interval=$poll_slow_interval
        fi
    elif ((elapsed < poll_fast_window)); then
        interval=$poll_fast_interval
    else
        interval=$poll_slow_interval
    fi
    sleep "$interval"
}

wait_for_reopen() {
    local daemon_bin=$1 started_at deadline now
    started_at=$(date +%s)
    deadline=$((started_at + reopen_timeout))
    while true; do
        new_daemon_reopened "$daemon_bin" && ! daemon_checking "$daemon_bin" && return 0
        now=$(date +%s)
        sleep_poll_interval "$started_at" "$now" "$deadline" || return 1
    done
}

readonly drain_lifted_log_text='msg="lifted the update drain a previous build requested"'
update_drain_lifted() {
    local log_size lifted_lines
    log_size=$(checkpoint_value LOG_SIZE)
    [[ "$log_size" =~ ^[0-9]+$ ]] || return 1
    lifted_lines=$(tail -c +$((10#$log_size + 1)) "$stderr_path" 2>/dev/null |
        grep -Fc "$drain_lifted_log_text") || return 1
    ((lifted_lines > 0))
}

daemon_pids() {
    lsof -t -- "$db_path.daemon.lock" 2>/dev/null || true
}

readonly update_serving=0 update_failed=1 update_still_checking=2 update_not_executing=3
watch_update_v2() {
    local daemon_bin=$1 timeout=$2 require_exec=$3 started_at deadline now
    update_lift_seen=false
    started_at=$(date +%s)
    deadline=$((started_at + timeout))
    while true; do
        if new_daemon_reopened "$daemon_bin"; then
            if [[ "$require_exec" == true ]]; then
                case "$(daemon_execution_state "$daemon_bin")" in
                ready) return "$update_serving" ;;
                not_executing) return "$update_not_executing" ;;
                esac
            else
                if ! daemon_checking "$daemon_bin"; then
                    return "$update_serving"
                fi
            fi
        fi
        now=$(date +%s)
        sleep_poll_interval "$started_at" "$now" "$deadline" || return "$update_failed"
    done
}

watch_update_legacy() {
    local daemon_bin=$1 timeout=$2
    local steady_seconds=60 extra_seconds=120 allowed_replacements=1
    local started_at main_deadline outer_deadline now next_deadline
    local lifted_before answered pids tracked_pid="" stable_since="" replacements=0 extended=false
    update_lift_seen=false
    started_at=$(date +%s)
    main_deadline=$((started_at + timeout))
    outer_deadline=$((main_deadline + extra_seconds))
    while true; do
        answered=false
        if new_daemon_reopened "$daemon_bin"; then
            daemon_checking "$daemon_bin" || return "$update_serving"
            answered=true
        fi

        now=$(date +%s)
        lifted_before=$update_lift_seen
        if [[ "$update_lift_seen" == false ]] && { [[ "$answered" == true ]] || update_drain_lifted; }; then
            update_lift_seen=true
            stable_since=""
        fi
        pids=$(daemon_pids)
        if [[ -n "$tracked_pid" && $'\n'"$pids"$'\n' == *$'\n'"$tracked_pid"$'\n'* ]]; then
            if [[ "$update_lift_seen" == true ]]; then
                if [[ -z "$stable_since" ]] || ((now < stable_since)); then
                    stable_since=$now
                fi
            fi
        elif [[ "$pids" =~ ^[0-9]+$ ]]; then
            if [[ -n "$tracked_pid" && "$lifted_before" == true ]]; then
                replacements=$((replacements + 1))
            fi
            tracked_pid=$pids
            if [[ "$update_lift_seen" == true ]]; then
                stable_since=$now
            else
                stable_since=""
            fi
        else
            stable_since=""
        fi

        if ((now >= main_deadline)); then
            [[ "$update_lift_seen" == true ]] || return "$update_failed"
            ((replacements <= allowed_replacements)) || return "$update_failed"
            if [[ -n "$stable_since" ]] && ((now - stable_since >= steady_seconds)); then
                return "$update_still_checking"
            fi
            ((now < outer_deadline)) || return "$update_failed"
            if [[ "$extended" == false ]]; then
                echo "$transaction_name: the new freesided lifted the drain but hasn't finished its start checks; checking for up to ${extra_seconds}s more that it keeps running"
                extended=true
            fi
            next_deadline=$outer_deadline
        else
            next_deadline=$main_deadline
        fi
        sleep_poll_interval "$started_at" "$now" "$next_deadline" || return "$update_failed"
    done
}

watch_update() {
    local daemon_bin=$1 timeout=$2
    if [[ "$checkpoint_format" == legacy ]]; then
        watch_update_legacy "$daemon_bin" "$timeout"
    else
        watch_update_v2 "$daemon_bin" "$timeout" "$checkpoint_require_execution"
    fi
}

daemon_executes() {
    local daemon_bin=$1 status
    status=$("$daemon_bin" execution status -db "$db_path" 2>/dev/null) || return 1
    [[ "$(jq -r 'if type == "object" then .executes == true else false end' \
        <<<"$status" 2>/dev/null)" == true ]]
}

start_and_wait_for_daemon() {
    local log_size start_output="" start_rc=0 last_start_error="" error_detail
    local drain_notice=""
    if [[ "$drain_requested" == true ]]; then
        drain_notice="
  The update drain is still in force, so the running daemon holds all work;
  lift it with:
  \"$destination/Contents/Resources/freesided\" drain -cancel -db \"$db_path\""
    fi
    log_size=$(daemon_log_size)
    echo "$transaction_name: starting the new freesided and waiting up to ${reopen_timeout}s for it to serve"
    start_output=$(app_daemon start 2>&1) || start_rc=$?
    note_outcome not_serving
    case "$start_rc" in
    0 | 4) ;;
    3)
        die "$destination is installed, but the $target daemon needs Login Items
  approval before macOS will start it; only that approval is missing. Approve
  Freeside in System Settings > General > Login Items, then start it from the
  Freeside menu.${drain_notice}"
        ;;
    *)
        die "$destination is installed, but starting the $target daemon failed
  (FreesideMac daemon start exited $start_rc${start_output:+: $start_output}).
  No update checkpoint was taken, so the previous app was not kept; fix the
  problem and install again.${drain_notice}"
        ;;
    esac
    if wait_for_reopen "$destination/Contents/Resources/freesided"; then
        note_outcome not_executing
        [[ "$old_daemon_executes" == false ]] ||
            daemon_executes "$destination/Contents/Resources/freesided" ||
            die "the new freesided serves without executing, and the daemon it
  replaced executed. Its blocking attention item names the cause (often
  composition_failed); read it in the app, check
  \"$destination/Contents/Resources/freesided\" execution status -db \"$db_path\"
  then fix the cause and restart the daemon from the Freeside menu. No update
  checkpoint was taken, so the previous app was not kept."
        note_outcome serving
        echo "$transaction_name: the new freesided is serving"
        return 0
    fi
    if [[ -f "$stderr_path" ]]; then
        last_start_error=$(tail -c +$((log_size + 1)) "$stderr_path" 2>/dev/null |
            grep '^freesided: ' | tail -n 1 || true)
    fi
    if [[ -n "$last_start_error" ]]; then
        error_detail="last start error: $last_start_error"
    else
        error_detail="it logged no 'freesided:' error line during this run"
    fi
    die "the new freesided did not serve within $reopen_timeout seconds ($error_detail).
  See $stderr_path for the daemon log.
  No update checkpoint was taken, so the previous app was not kept; fix the
  problem and install again.${drain_notice}"
}

pending_update_interrupted() {
    trap - INT TERM
    echo "$transaction_name: interrupted; $retry_action to finish checking this update" >&2
    exit 130
}

restore_checkpoint() {
    local reason=$1 sha=$2 rc=0 error_file="$checkpoint_dir/undo-update.stderr" daemon_state
    for attempt in $(seq 12); do
        rc=0
        "$checkpoint_dir/freesided" undo-update -db "$db_path" \
            -checkpoint "$checkpoint_dir/freeside.db" -sha256 "$sha" 2>"$error_file" || rc=$?
        if [[ "$rc" -ne 1 || "$attempt" -eq 12 ]] ||
            ! grep -Fq "stop the daemon first" "$error_file"; then
            break
        fi
        sleep 5
    done
    case "$rc" in
    0) note_outcome database_restored ;;
    3)
        cat "$error_file" >&2
        echo "$transaction_name: the new freesided lifted the drain, so its database stays; starting it again" >&2
        if app_daemon start; then
            daemon_state="The new daemon was started again."
        elif [[ -n "$(daemon_pids)" ]]; then
            daemon_state="The new daemon is running but hasn't answered yet; leave it running."
        else
            daemon_state="The new daemon did not start; start it from the Freeside menu."
        fi
        rm -rf "$superseded"
        discard_checkpoint
        note_outcome new_build_kept
        die "$reason, but the new build had already lifted the update drain, so
  nothing was restored: the new build may have recorded work, and restoring the
  old database would discard it. $daemon_state
  The new build either failed after it lifted the drain or lifted it just as
  the undo began. Check its blocking attention item in the app, run
  \"$destination/Contents/Resources/freesided\" execution status -db \"$db_path\"
  and read $stderr_path, then fix the cause or install a fix."
        ;;
    *)
        cat "$error_file" >&2
        if [[ -n "$(daemon_pids)" ]]; then
            daemon_state="The daemon is still running. $retry_sentence to retry the undo."
        else
            daemon_state="The daemon was asked to stop. $retry_sentence to retry
  the undo, or start the new daemon with
  \"$destination/Contents/MacOS/FreesideMac\" daemon start."
        fi
        die "$reason, and the database could not be put back (freesided
  undo-update exited $rc). $daemon_state
  The checkpoint stays at $checkpoint_dir."
        ;;
    esac
}

previous_app_is_installed() {
    local new_digest=$1 inode digest
    [[ -d "$destination" ]] || return 1
    inode=$(stat -f %i "$destination" 2>/dev/null) || return 1
    digest=$(plutil -extract FreesideDaemonDigest raw -o - "$destination/Contents/Info.plist" 2>/dev/null || true)
    [[ "$inode" == "$(checkpoint_value PREVIOUS_APP_INODE)" || "$digest" != "$new_digest" ]]
}

restore_superseded_app() {
    local reason=$1 new_digest=$2 digest
    if [[ ! -e "$superseded" && ! -L "$superseded" ]]; then
        previous_app_is_installed "$new_digest" ||
            die "$reason. The database was put back, but the previous app is not at
  $superseded; install the previous build, then lift the drain with
  \"$checkpoint_dir/freesided\" drain -cancel -db \"$db_path\"."
        return 0
    fi
    recovery_app_is_valid "$superseded" ||
        die "$reason. The database was put back, but the previous app at
  $superseded is $recovery_validation_error; it was left in place."
    if [[ -e "$destination" || -L "$destination" ]]; then
        [[ ! -e "$rejected" && ! -L "$rejected" ]] ||
            die "$reason. The database was put back, but $rejected is occupied,
  so the failed app could not move aside; inspect it, then $retry_action."
        rename_exclusively "$destination" "$rejected" ||
            die "$reason. The database was put back, but the failed app could not
  move aside; $retry_action."
        digest=$(plutil -extract FreesideDaemonDigest raw -o - "$rejected/Contents/Info.plist" 2>/dev/null || true)
        if [[ "$digest" == "$new_digest" ]]; then
            rm -rf "$rejected"
        else
            echo "$transaction_name: left an app that is not the failed build at $rejected" >&2
        fi
    fi
    rename_exclusively "$superseded" "$destination" ||
        die "$reason. The database was put back, but the previous app could not
  return from $superseded; $retry_action."
    recovery_app_is_valid "$destination" ||
        die "$reason. The app put back at $destination is $recovery_validation_error."
    echo "$transaction_name: put the previous app back at $destination"
}

cancel_restored_drain() {
    for _ in $(seq 12); do
        "$checkpoint_dir/freesided" drain -db "$db_path" -cancel >/dev/null 2>&1 && return 0
        sleep 5
    done
    return 1
}

undo_failed_update() {
    local reason=$1 sha new_digest taken_at
    load_checkpoint_metadata "$reason"
    sha=$(checkpoint_value CHECKPOINT_SHA256)
    new_digest=$(checkpoint_value NEW_DAEMON_DIGEST)
    taken_at=$(checkpoint_value CHECKPOINT_TAKEN_AT)
    [[ -n "$sha" && -n "$new_digest" && -x "$checkpoint_dir/freesided" ]] ||
        die "$reason, but the update checkpoint at $checkpoint_dir is incomplete,
  so nothing was undone. Inspect it before retrying."
    trap pending_update_interrupted INT TERM
    note_phase restoring
    echo "$transaction_name: $reason; undoing the update" >&2
    quit_running_app
    if [[ -e "$checkpoint_dir/freeside.db" || -e "$db_path.update-failed" || -e "$db_path.update-restore" ]]; then
        app_daemon stop ||
            echo "$transaction_name: the app did not confirm the daemon stopped; trying the undo anyway" >&2
        restore_checkpoint "$reason" "$sha"
    fi
    restore_superseded_app "$reason" "$new_digest"
    if ! app_daemon start; then
        [[ -z "$(daemon_pids)" ]] ||
            die "$reason. The database and the previous app are back, and its daemon
  is running but hasn't answered yet. Wait until it answers, then $retry_action
  to lift the drain."
        die "$reason. The database and the previous app are back, but its daemon
  did not start. Start it from the Freeside menu, then $retry_action to
  lift the drain. If it cannot open the database because a newer build
  migrated it since, remove $checkpoint_dir and install a build that can."
    fi
    cancel_restored_drain ||
        die "$reason. The database and the previous app are back and its daemon
  runs, but its update drain could not be lifted. $retry_sentence, or run
  \"$checkpoint_dir/freesided\" drain -cancel -db \"$db_path\"."
    discard_checkpoint
    trap - INT TERM
    note_outcome undone
    if [[ "$checkpoint_format" == v2 ]]; then
        die "undid the update: $reason. The previous app and daemon serve again
  with the pre-migration database and any unresolved mint holds preserved."
    fi
    die "undid the update: $reason. The previous app and daemon serve again,
  with the database as checkpointed at ${taken_at:-an unrecorded time}; changes
  made after then were discarded."
}

resolve_pending_update() {
    local update_result=$update_failed
    [[ -e "$checkpoint_dir" || -L "$checkpoint_dir" ]] || return 0
    if [[ ! -e "$checkpoint_dir/swapped" ]]; then
        rm -rf "$checkpoint_dir"
        echo "$transaction_name: removed an update checkpoint a run left before its swap"
        return 0
    fi
    load_checkpoint_metadata "a previous install stopped before the new freesided reopened"
    if [[ -e "$checkpoint_dir/freeside.db" && ! -e "$db_path.update-failed" && ! -e "$db_path.update-restore" ]]; then
        update_result=0
        watch_update "$checkpoint_dir/freesided" 0 || update_result=$?
    fi
    case "$update_result" in
    "$update_serving")
        rm -rf "$superseded"
        discard_checkpoint
        echo "$transaction_name: the previous update's new freesided reopened; removed its checkpoint and the previous app"
        ;;
    "$update_still_checking")
        rm -rf "$superseded"
        discard_checkpoint
        note_outcome still_checking
        die "the previous update is installed, and its freesided is still running its
  start checks. Leave it running. This run installed nothing; $retry_action
  once they finish."
        ;;
    "$update_not_executing")
        undo_failed_update "the previous update's new freesided serves without executing, and the daemon it replaced executed"
        ;;
    *) undo_failed_update "a previous install stopped before the new freesided reopened" ;;
    esac
}

designated_requirement() {
    codesign --display --requirements - "$1" 2>&1 |
        sed -n 's/^#* *designated => //p'
}

developer_id_requirement() {
    printf 'anchor apple generic and identifier "%s" and certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = "%s"' "$1" "$2"
}

plist_value() {
    plutil -extract "$2" raw -o - "$1" 2>/dev/null
}

assert_destination_replaceable() {
    [[ -e "$destination" || -L "$destination" ]] || return 0
    [[ -d "$destination" && ! -L "$destination" ]] ||
        die "$destination exists and is not an app bundle; move it aside"
    local installed_id
    installed_id="$(plutil -extract CFBundleIdentifier raw -o - \
        "$destination/Contents/Info.plist" 2>/dev/null || true)"
    [[ "$installed_id" == "$bundle_id" ]] ||
        die "$destination holds bundle id '${installed_id:-unknown}', not $bundle_id; move it aside"
    if [[ -e "$recovery_guard" || -L "$recovery_guard" ]]; then
        [[ -d "$recovery_guard" && ! -L "$recovery_guard" ]] ||
            die "the recovery guard at $recovery_guard is not a directory; inspect it before retrying"
        codesign --verify --strict "$destination" ||
            die "the recovery guard refused to replace an app that failed signature verification at
  $destination. It was preserved; retry to quarantine it before rebuilding."
    fi
}

invalidate_registration() {
    if [[ "$marker_recorded" == false ]]; then
        ! registration_is_current || marker_was_set=true
        marker_recorded=true
    fi
    defaults delete "$bundle_id" "$registration_marker" >/dev/null 2>&1 || true
}

drain_daemon() {
    "$bundled_daemon" drain -db "$db_path" "$@" >/dev/null 2>"$drain_error"
}

undo_update() {
    trap '' INT TERM
    if [[ "$checkpoint_taken" == true ]]; then
        checkpoint_taken=false
        discard_checkpoint
    fi
    if [[ "$drain_requested" == true ]]; then
        if drain_daemon -cancel; then
            drain_requested=false
            echo "$transaction_name: canceled the drain; the installed daemon keeps serving" >&2
        else
            drain_requested=false
            cat "$drain_error" >&2
            echo "$transaction_name: could not cancel the drain request. If a drain is in" >&2
            echo "  force, lift it once the daemon runs: \"$bundled_daemon\" drain -cancel -db \"$db_path\"" >&2
        fi
    fi
    if [[ "$marker_was_set" == true ]]; then
        marker_was_set=false
        defaults write "$bundle_id" "$registration_marker" -bool true ||
            echo "$transaction_name: could not restore $registration_marker for $bundle_id" >&2
    fi
}

undo_update_and_abort() {
    undo_update
    trap - EXIT
    exit 130
}

drain_blocker_lines() {
    jq -r 'if has("blocker_details")
        then [.blocker_details[] | "\(.kind) \(.id)"]
        else [.blockers[]? | "\(.kind) \(.count)"] end | sort | .[]' <<<"$1"
}

warn_drain_stuck() {
    local identities=$1 lines=$2
    echo "$transaction_name: the drain looks stuck: everything it waits on has blocked for $drain_stuck_after seconds."
    if [[ "$identities" == true ]]; then
        echo "  Still blocking:"
        if [[ -n "$lines" ]]; then
            printf '    %s\n' "${lines//$'\n'/$'\n'    }"
        else
            echo "    nothing named; the drain has not taken effect"
        fi
    else
        echo "  The running daemon reports counts only, so the identities of the blocking"
        echo "  work are unavailable. Still blocking:"
        [[ -z "$lines" ]] || awk '{ print "    " $2 " " $1 }' <<<"$lines"
    fi
    print_stuck_drain_recovery
}

wait_for_drain() {
    local readiness ready blockers kept lines identities now since started_at=""
    local waiting_on="" seen=false warned=false warned_on="" tracked="" keeping=0
    while true; do
        if ! readiness=$("$bundled_daemon" drain -db "$db_path" -status -update-target 2>"$drain_error"); then
            cat "$drain_error" >&2
            die "could not read the daemon's restart readiness"
        fi
        ready=$(jq -r '.ready | if type == "boolean" then . else error("no ready flag") end' \
            <<<"$readiness") || die "unreadable restart readiness: $readiness"
        kept=$(jq -r '.cordoned_launches_kept // 0 | if type == "number" then . else error("bad count") end' \
            <<<"$readiness") || die "unreadable restart readiness: $readiness"
        if [[ "$kept" != "$keeping" ]]; then
            [[ "$kept" == 0 ]] || echo "$transaction_name: $kept cordoned launches keep running across the update"
            keeping=$kept
        fi
        [[ "$ready" == false ]] || return 0
        blockers=$(jq -r '[.blockers[]? | "\(.count) \(.kind)"] | join(", ")' \
            <<<"$readiness") || die "unreadable restart readiness: $readiness"
        identities=$(jq -r 'has("blocker_details")' <<<"$readiness") ||
            die "unreadable restart readiness: $readiness"
        lines=$(drain_blocker_lines "$readiness") || die "unreadable restart readiness: $readiness"
        now=$(date +%s)
        [[ -n "$started_at" ]] || started_at=$now
        tracked=$(awk -v now="$now" -F '\t' '
            FILENAME == ARGV[1] { first[substr($0, index($0, "\t") + 1)] = $1; next }
            { print (($0 in first) ? first[$0] : now) "\t" $0 }
        ' <(printf '%s' "$tracked") <(printf '%s\n' "$lines"))
        since=$(cut -f1 <<<"$tracked" | sort -n | tail -n 1)
        if [[ "$seen" == false || "$lines" != "$waiting_on" ]]; then
            echo "$transaction_name: waiting for the daemon to drain: ${blockers:-the drain to take effect}"
            [[ "$identities" == false || -z "$lines" ]] || printf '  %s\n' "${lines//$'\n'/$'\n'  }"
            seen=true
            waiting_on=$lines
        fi
        if [[ "$warned" == false || "$lines" != "$warned_on" ]] && ((now - since >= drain_stuck_after)); then
            warn_drain_stuck "$identities" "$lines"
            warned=true
            warned_on=$lines
        fi
        drain_wait_tick "$readiness" "$warned"
        sleep_poll_interval "$started_at" "$now"
    done
}

destination_is_staged_bundle() {
    [[ -n "$staged_inode" ]] || return 1
    local current
    current="$(stat -f %i "$destination" 2>/dev/null)" || return 1
    [[ "$current" == "$staged_inode" ]]
}

roll_back_install() {
    undo_update
    restore_previous_install
}

restore_previous_install() {
    if [[ -d "$superseded" ]]; then
        if destination_is_staged_bundle; then
            rm -rf "$destination"
        elif [[ -e "$destination" || -L "$destination" ]]; then
            echo "$transaction_name: something else now occupies $destination," >&2
            echo "  so the previous install was left at $superseded; move it back" >&2
            return 0
        fi
        mv "$superseded" "$destination" &&
            echo "$transaction_name: restored the previous install" >&2
    elif destination_is_staged_bundle; then
        rm -rf "$destination"
        echo "$transaction_name: removed the unverified install; there was no" >&2
        echo "  previous one to restore" >&2
    fi
}

roll_back_and_abort() {
    roll_back_install
    trap - EXIT
    exit 130
}

installed_daemon_matches_new() {
    local installed_digest installed_helper_requirement new_helper_requirement
    [[ -d "$destination" && -f "$installed_daemon" ]] &&
        installed_digest=$(plist_value "$destination/Contents/Info.plist" FreesideDaemonDigest) &&
        [[ "$installed_digest" == "$new_daemon_digest" ]] &&
        cmp -s "$installed_launch_agent" "$launch_agent_plist" &&
        installed_helper_requirement=$(designated_requirement "$installed_daemon") &&
        new_helper_requirement=$(designated_requirement "$bundled_daemon") &&
        [[ -n "$installed_helper_requirement" &&
            "$installed_helper_requirement" == "$new_helper_requirement" ]]
}

registration_is_current() {
    [[ "$(defaults read "$bundle_id" "$registration_marker" 2>/dev/null)" == 1 ]]
}

run_database_check() {
    local review_flag=""
    if [[ "$target" == prod && "$old_daemon_executes" == true ]]; then
        review_flag=-require-review-approval
    fi
    "$bundled_daemon" check-database -environment "$target" -db "$db_path" \
        -state-dir "$daemon_state_dir" ${review_flag:+"$review_flag"} ||
        die "the new freesided failed its database check; the installed app and daemon are unchanged"
    [[ -z "$review_flag" ]] || review_approval_checked=true
}

check_new_daemon_database() {
    if [[ -e "$db_path" ]]; then
        if [[ "$daemon_unchanged" == false ]] && ! cmp -s "$installed_daemon" "$bundled_daemon" &&
            daemon_executes "$bundled_daemon"; then
            old_daemon_executes=true
        fi
        echo "$transaction_name: checking the new freesided against a copy of the $target database"
        run_database_check
    else
        echo "$transaction_name: skipped the database check: the $target tier has no database yet"
    fi
}

drain_running_daemon() {
    local new_commit=$1 force_drain=$2 installed_commit drain_flag="" drain_kind=drain
    installed_commit="none, a first install"
    if [[ -d "$destination" ]]; then
        installed_commit=$(plist_value "$destination/Contents/Info.plist" FreesideBuildCommit) ||
            installed_commit="unknown, installed before the commit was recorded"
    fi
    echo "$transaction_name: installed commit: $installed_commit"
    echo "$transaction_name: new commit: $new_commit"
    if [[ "$force_drain" == true ]]; then
        drain_flag=-force
        drain_kind="forced drain"
    fi
    if [[ "$old_daemon_executes" == false ]] && daemon_executes "$bundled_daemon"; then
        old_daemon_executes=true
    fi
    if [[ "$old_daemon_executes" == true ]]; then
        echo "$transaction_name: the running daemon executes; the new one must execute too"
        if [[ "$target" == prod && "$review_approval_checked" == false && -e "$db_path" ]]; then
            echo "$transaction_name: the reviewer approval wasn't checked with the database; checking it before the drain"
            run_database_check
        fi
    fi
    drain_requested=true
    trap undo_update EXIT
    trap undo_update_and_abort INT TERM
    note_phase draining
    if drain_daemon ${drain_flag:+"$drain_flag"}; then
        echo "$transaction_name: requested a $drain_kind; waiting until the daemon is ready to restart"
        wait_for_drain
        echo "$transaction_name: the daemon is drained and ready to restart"
        note_phase drained
        invalidate_registration
    elif grep -Fq "no daemon is running" "$drain_error"; then
        drain_requested=false
        trap - EXIT INT TERM
        echo "$transaction_name: no $target daemon is running, so there is nothing to drain"
    elif grep -Fq -e "has published no control address yet" \
        -e "is still running its start-up checks" "$drain_error"; then
        trap - EXIT INT TERM
        cat "$drain_error" >&2
        die "the running daemon is still starting, so nothing was replaced. It drains
  once its start checks finish: leave it running, then $retry_action."
    else
        cat "$drain_error" >&2
        die "the running daemon could not drain, so nothing was replaced. Stop the
  daemon from the Freeside menu, then $retry_action."
    fi
}

checkpoint_update() {
    if [[ "$daemon_unchanged" == true ]]; then
        echo "$transaction_name: no update checkpoint: the daemon is unchanged and keeps running"
    elif [[ ! -d "$destination" ]]; then
        echo "$transaction_name: no update checkpoint: a first install has no previous app to restore"
    elif [[ "$drain_requested" == false ]]; then
        echo "$transaction_name: no update checkpoint: no $target daemon is running, so no drain marks the update"
    else
        note_phase checkpointing
        take_update_checkpoint
    fi
}

replace_installed_app() {
    local aside_error
    note_phase replacing
    mkdir -p "$install_dir"
    rm -rf "$staged" "$superseded"
    ditto "$new_app" "$staged"
    staged_inode="$(stat -f %i "$staged")"
    assert_destination_replaceable
    trap roll_back_install EXIT
    trap roll_back_and_abort INT TERM
    if [[ "$daemon_unchanged" == false ]]; then
        invalidate_registration
    fi
    if [[ -e "$destination" ]]; then
        if [[ "$checkpoint_taken" == true ]]; then
            : >"$checkpoint_dir/swapped"
        fi
        mv "$destination" "$superseded"
        if [[ -e "$recovery_guard" || -L "$recovery_guard" ]] &&
            ! recovery_app_is_valid "$superseded"; then
            aside_error=$recovery_validation_error
            if rename_exclusively "$superseded" "$destination"; then
                die "the recovery-guarded app changed before replacement: $aside_error.
  The moved object was returned to $destination and preserved."
            fi
            die "the recovery-guarded app changed before replacement: $aside_error.
  It remains at $superseded because $destination is occupied; inspect both
  paths before retrying."
        fi
    fi
    [[ ! -e "$destination" && ! -L "$destination" ]] ||
        die "$destination reappeared mid-swap; nothing was replaced"
    mv "$staged" "$destination"
    verify_installed_app "$destination"
    note_outcome installed
    trap - EXIT INT TERM
    if [[ "$checkpoint_taken" == true ]]; then
        trap pending_update_interrupted INT TERM
    else
        rm -rf "$superseded"
    fi
}

finish_update() {
    local launch=$1 start_daemon=$2 update_result=0 new_daemon_executes=true failure
    if [[ "$daemon_unchanged" == false && "$checkpoint_taken" == false && "$start_daemon" == true ]]; then
        note_phase restarting
        start_and_wait_for_daemon
    fi
    if [[ "$drain_requested" == true ]]; then
        note_phase restarting
        echo "$transaction_name: opening the new app, which restarts the drained daemon on the new build"
    fi
    if [[ "$launch" == true || "$drain_requested" == true ]]; then
        open "$destination" || die "could not open $destination"
    fi
    [[ "$checkpoint_taken" == true ]] || return 0

    load_checkpoint_metadata "the new freesided did not start and lift the drain within $reopen_timeout seconds"
    echo "$transaction_name: waiting up to ${reopen_timeout}s for the new freesided to start and lift the drain"
    watch_update "$checkpoint_dir/freesided" "$reopen_timeout" || update_result=$?
    case "$update_result" in
    "$update_serving")
        trap - INT TERM
        if [[ "$checkpoint_format" != v2 && "$old_daemon_executes" == true ]] &&
            ! daemon_executes "$checkpoint_dir/freesided"; then
            new_daemon_executes=false
        fi
        rm -rf "$superseded"
        discard_checkpoint
        if [[ "$new_daemon_executes" == false ]]; then
            note_outcome not_executing
            die "the new freesided started and lifted the drain, but it serves without
  executing, and the daemon it replaced executed. Nothing was restored: the
  drain has lifted, so undo-update refuses, and the new build stays. Its
  blocking attention item names the cause (often composition_failed); read it
  in the app, check
  \"$destination/Contents/Resources/freesided\" execution status -db \"$db_path\"
  then fix the cause and restart the daemon from the Freeside menu."
        fi
        note_outcome serving
        echo "$transaction_name: the new freesided started and lifted the drain; removed the checkpoint and the previous app"
        ;;
    "$update_still_checking")
        trap - INT TERM
        rm -rf "$superseded"
        discard_checkpoint
        note_outcome still_checking
        echo "$transaction_name: the update is installed, and the new freesided is still running its
  start checks. Leave it running; it executes once they pass. The installer
  hasn't confirmed that it executes; once they finish, check with
  \"$destination/Contents/Resources/freesided\" execution status -db \"$db_path\""
        ;;
    "$update_not_executing")
        undo_failed_update "the new freesided serves without executing, and the daemon it replaced executed"
        ;;
    *)
        failure="the new freesided did not start and lift the drain within $reopen_timeout seconds"
        if [[ "$checkpoint_format" == legacy ]] && { [[ "$update_lift_seen" == true ]] || update_drain_lifted; }; then
            failure="the new freesided did not keep running"
        fi
        undo_failed_update "$failure"
        ;;
    esac
}
