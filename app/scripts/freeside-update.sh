#!/bin/bash
# freeside-update — installs a published Freeside release (issue #2939).
#
# It ships in a release-installed Freeside.app as
# Contents/Resources/freeside-update, sealed by the app's signature, beside
# mac-update-transaction.sh, whose steps it runs. It needs no checkout, build
# tools, or publisher credentials. The daemon never runs it.
#
# Usage:
#   freeside-update start <operation-dir>    install the staged release
#   freeside-update resume <operation-dir>   finish or undo an interrupted one
#   freeside-update install [--confirm-re-pair] [--force]
#                                            install the release this script is
#                                            in, from a terminal
#
# The app copies this script and the library into the operation directory,
# <state>/daemon/release-update, and starts the copy, because the update
# replaces the bundle they came from. `install` does the same from a terminal,
# for a first install or to replace a source install. It first settles an update
# that stopped partway, because a source install's menu has no Finish Checking.
#
# The operation directory holds:
#   request.json            the release the operator chose, written by the app
#                           from the verified feed and its own Info.plist
#   staged/Freeside.app     the unpacked release
#   status.json             this script's progress, replaced atomically
#   cancel, force           the operator's requests, read on each drain poll;
#                           cancel works only before the swap
#   drain-requested, marker-was-set
#                           what an interrupted run has to put back
#   operation.log, lock
#
# The helper and everything it starts hold an flock on lock through descriptor
# 9, so the lock is free only once all of them are gone, and a status that isn't
# finished while it's free means the run was interrupted. The transaction runs
# in a child, because the library exits through traps: the parent turns its end
# into the final status and reopens the app.
#
# A drain outlives the daemon that accepted it, and only a daemon whose bytes
# differ lifts it on its own. When the daemon stops before a canceled update's
# drain could be lifted, drain-requested stays, and the menu offers Finish
# Checking for as long as it does. It doesn't block a later update, since the
# daemon may be stopped because it's broken; `resume` lifts it once the daemon
# runs again.
#
# status.json's "ready" is true only when the chosen release is installed and
# its daemon answered on the tier's port with that release's build. Host
# rollout (#4637) may read it with "target"; no other outcome, and no ordinary
# restart, sets it.
#
# Nothing from the staged app runs until verify_release_app passes: its
# signature chains to the installed release's Team ID, it's notarized with a
# stapled ticket, and its sealed Info.plist matches the request. The feed is
# never read here, and request.json holds no path or command taken from it.
#
# Exit codes: 0 done, 1 failed, 64 usage, 75 another operation holds the lock.
# shellcheck disable=SC2016 # jq programs use jq variables
set -euo pipefail
export PATH=/usr/bin:/bin:/usr/sbin:/sbin
umask 077

helper_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
# shellcheck source=app/scripts/mac-update-transaction.sh
source "$helper_dir/mac-update-transaction.sh"

readonly release_bundle_id=ai.freeside.app.macos
readonly release_daemon_id=ai.freeside.freesided
readonly release_daemon_label=ai.freeside.daemon

operation_dir=""
request=""
status_file=""

die() {
    echo "freeside-update: $1" >&2
    [[ -z "$operation_dir" || ! -d "$operation_dir" ]] || printf '%s\n' "$1" >"$operation_dir/error"
    exit 1
}

use_operation() {
    operation_dir=$1
    [[ "$operation_dir" == /*/release-update && -d "$operation_dir" && ! -L "$operation_dir" ]] ||
        die "not an update operation directory: $operation_dir"
    request="$operation_dir/request.json"
    status_file="$operation_dir/status.json"
    staged_release="$operation_dir/staged/Freeside.app"
    [[ -f "$request" ]] || die "the update has no request at $request"
}

requested() {
    jq -er --arg key "$1" '.[$key] | if type == "string" or type == "number" then tostring else error("missing \($key)") end' \
        "$request" || die "the update request has no $1"
}

write_status() {
    local changes=$1
    shift
    local current='{}'
    [[ ! -s "$status_file" ]] || current=$(cat "$status_file")
    jq -n --argjson current "$current" --slurpfile request "$request" \
        --arg now "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$@" \
        '$current + {schema: 1, target: ($request[0] | {channel, sequence, version, commit, launcher_build}), updated_at: $now}
         + ('"$changes"')' >"$status_file.new"
    mv -f "$status_file.new" "$status_file"
}

note_phase() {
    case "$1" in
    draining)
        ! registration_is_current || : >"$operation_dir/marker-was-set"
        : >"$operation_dir/drain-requested"
        ;;
    checkpointing)
        rm -f "$operation_dir/cancel"
        ;;
    esac
    write_status '{phase: $phase, blockers: [], stuck: false, checkpoint_taken_at: $taken}' \
        --arg phase "$1" --arg taken "$(checkpoint_value CHECKPOINT_TAKEN_AT)"
}

note_outcome() {
    printf '%s\n' "$1" >"$operation_dir/outcome"
}

print_stuck_drain_recovery() { :; }

drain_wait_tick() {
    local readiness=$1 stuck=$2
    if [[ -e "$operation_dir/cancel" ]]; then
        note_outcome canceled
        die "The update was canceled. The installed app and daemon are unchanged."
    fi
    if [[ -e "$operation_dir/force" && "$forced" == false ]]; then
        drain_daemon -force || die "The daemon refused to cancel its running work, so nothing was replaced: $(cat "$drain_error")"
        forced=true
    fi
    write_status '{forced: $forced, stuck: $stuck, kept: ($readiness.cordoned_launches_kept // 0),
        identified: ($readiness | has("blocker_details")),
        blockers: (if ($readiness | has("blocker_details"))
            then [$readiness.blocker_details[] | {kind, id}]
            else [$readiness.blockers[]? | {kind, count}] end)}' \
        --argjson readiness "$readiness" --argjson forced "$forced" --argjson stuck "$stuck"
}

rename_exclusively() {
    local app
    for app in "$superseded" "$destination" "$staged_release"; do
        if can_rename_with "$app"; then
            "$app/Contents/MacOS/FreesideMac" rename-exclusive "$1" "$2"
            return
        fi
    done
    echo "freeside-update: no verified release is left to rename with" >&2
    return 1
}

can_rename_with() {
    local operation_dir=""
    if [[ "$1" == "$staged_release" ]]; then
        (verify_release_app "$1" "$(requested team)") 2>/dev/null
    else
        plist_value "$1/Contents/Info.plist" FreesideReleaseTeam >/dev/null &&
            codesign --verify --strict "$1" 2>/dev/null
    fi
}

require_release_value() {
    local app=$1 key=$2 expected=$3 actual
    actual=$(plist_value "$app/Contents/Info.plist" "$key") ||
        die "The staged release has no $key, so it was not installed."
    [[ "$actual" == "$expected" ]] ||
        die "The staged release's $key is '$actual', not the '$expected' that was chosen, so it was not installed."
}

require_hardened_arm64() {
    local signature
    signature=$(codesign --display --verbose=2 "$1" 2>&1) || signature=""
    grep -Eq '^CodeDirectory .*flags=0x[0-9a-f]+\([^)]*runtime' <<<"$signature" ||
        die "$2 was not signed with the hardened runtime, so it was not installed."
    grep -Eq '^Format=.*[( ]arm64[ )]' <<<"$signature" ||
        die "$2 isn't built for Apple silicon, so it was not installed."
}

verify_release_app() {
    local app=$1 team=$2 daemon agent
    daemon="$app/Contents/Resources/freesided"
    agent="$app/Contents/Library/LaunchAgents/$release_daemon_label.plist"
    [[ -d "$app" && ! -L "$app" ]] || die "There is no staged release to install."
    codesign --verify --deep --strict -R="$(developer_id_requirement "$release_bundle_id" "$team") and notarized" "$app" ||
        die "The staged release isn't a notarized app signed by team $team, so it was not installed."
    [[ -f "$app/Contents/CodeResources" ]] ||
        die "The staged release has no stapled notarization ticket, so it was not installed."
    spctl --assess --type execute "$app" ||
        die "Gatekeeper rejected the staged release, so it was not installed."
    codesign --verify --strict -R="$(developer_id_requirement "$release_daemon_id" "$team")" "$daemon" ||
        die "The staged release's daemon isn't signed by team $team, so it was not installed."
    require_hardened_arm64 "$app" "The staged release"
    require_hardened_arm64 "$daemon" "The staged release's daemon"
    require_release_value "$app" CFBundleIdentifier "$release_bundle_id"
    require_release_value "$app" FreesideEnvironment prod
    require_release_value "$app" FreesideReleaseTeam "$team"
    require_release_value "$app" CFBundleVersion "$(requested sequence)"
    require_release_value "$app" CFBundleShortVersionString "$(requested version)"
    require_release_value "$app" FreesideReleaseChannel "$(requested channel)"
    require_release_value "$app" FreesideBuildCommit "$(requested commit)"
    require_release_value "$app" FreesideDaemonBuild "$(requested daemon_build)"
    require_release_value "$app" FreesideDaemonDigest "$(requested daemon_digest)"
    require_release_value "$app" FreesideLauncherBuild "$(requested launcher_build)"
    [[ "$(plist_value "$agent" Label)" == "$release_daemon_label" &&
        "$(plist_value "$agent" BundleProgram)" == Contents/MacOS/FreesideMac &&
        "$(plutil -extract ProgramArguments json -o - "$agent" | jq -c .)" == '["FreesideMac","daemon","exec"]' ]] ||
        die "The staged release's LaunchAgent isn't the one a release ships, so it was not installed."
}

verify_installed_app() {
    verify_release_app "$1" "$(requested team)"
}

require_newer_than_installed() {
    local installed_sequence wanted
    wanted=$(requested sequence)
    [[ "$wanted" =~ ^[1-9][0-9]{0,17}$ ]] || die "The update request's sequence is malformed."
    [[ "$(plist_value "$destination/Contents/Info.plist" FreesideReleaseTeam)" == "$(requested team)" ]] ||
        die "The installed app isn't a release from the same team, so this update doesn't apply to it."
    installed_sequence=$(plist_value "$destination/Contents/Info.plist" CFBundleVersion) || installed_sequence=""
    [[ "$installed_sequence" =~ ^[1-9][0-9]{0,17}$ ]] ||
        die "The installed app has no release sequence, so this update doesn't apply to it."
    ((wanted > installed_sequence)) ||
        die "Release $wanted isn't newer than the installed release $installed_sequence, so it was not installed."
}

operator_stopped_daemon() {
    [[ "$(defaults read "$bundle_id" FreesideLaunchAgentOperatorDisabled 2>/dev/null)" == 1 ]]
}

target_is_installed() {
    [[ "$(plist_value "$destination/Contents/Info.plist" CFBundleVersion)" == "$(requested sequence)" &&
        "$(plist_value "$destination/Contents/Info.plist" FreesideBuildCommit)" == "$(requested commit)" ]]
}

confirm_target_serves() {
    local expected answered="" daemon="$destination/Contents/Resources/freesided"
    local started_at deadline now
    expected=$(requested daemon_build)
    if operator_stopped_daemon; then
        note_outcome installed_stopped
        return 0
    fi
    started_at=$(date +%s)
    deadline=$((started_at + 60))
    while true; do
        answered=$(curl --silent --fail --noproxy '*' --max-time 5 http://127.0.0.1:7331/health |
            jq -r '.version // empty' 2>/dev/null) || answered=""
        [[ "$answered" != "$expected" ]] || break
        now=$(date +%s)
        sleep_poll_interval "$started_at" "$now" "$deadline" || break
    done
    if [[ "$answered" != "$expected" ]]; then
        note_outcome unconfirmed
        die "The release is installed, but the daemon at 127.0.0.1:7331 answers as '${answered:-nothing}', not build $expected."
    fi
    case "$(daemon_execution_state "$daemon")" in
    checking)
        note_outcome still_checking
        return 0
        ;;
    ready | not_executing) ;;
    *)
        note_outcome unconfirmed
        die "The release is installed and its daemon answers, but its execution status could not be read."
        ;;
    esac
    new_daemon_reopened "$daemon" || {
        note_outcome unconfirmed
        die "The release is installed and its daemon answers, but it still holds new work for an update."
    }
    note_outcome ready
}

put_back_interrupted_drain() {
    [[ -e "$operation_dir/drain-requested" ]] || return 0
    if ! target_is_installed; then
        if [[ -e "$operation_dir/marker-was-set" ]]; then
            defaults write "$bundle_id" "$registration_marker" -bool true
            rm -f "$operation_dir/marker-was-set"
        fi
        [[ -n "$(daemon_pids)" ]] || return 0
        cancel_drain_with "$destination/Contents/Resources/freesided" ||
            die "The interrupted update's drain could not be lifted. $retry_sentence to try again."
    fi
    forget_drain
}

forget_drain() {
    rm -f "$operation_dir/drain-requested" "$operation_dir/marker-was-set"
}

cancel_drain_with() {
    local started_at deadline now
    started_at=$(date +%s)
    deadline=$((started_at + 60))
    while true; do
        "$1" drain -db "$db_path" -cancel >/dev/null 2>&1 && return 0
        now=$(date +%s)
        sleep_poll_interval "$started_at" "$now" "$deadline" || return 1
    done
}

refuse_foreign_drain() {
    local readiness
    readiness=$("$bundled_daemon" drain -db "$db_path" -status 2>/dev/null) || return 0
    [[ "$(jq -r '.drain == null' <<<"$readiness" 2>/dev/null)" != false ]] ||
        die "The daemon is already draining for another update. Finish or cancel that one first."
}

settle_daemon_change() {
    if cmp -s "$installed_daemon" "$bundled_daemon"; then
        [[ ! -e "$operation_dir/drain-requested" ]] ||
            die "This release carries the same daemon, which can't lift the drain an earlier update left. Start the daemon from the Freeside menu, $retry_action, then update."
        refuse_foreign_drain
        if installed_daemon_matches_new && registration_is_current; then
            daemon_unchanged=true
            return 0
        fi
        [[ -z "$(daemon_pids)" ]] ||
            die "This release carries the same daemon, but the running one isn't registered the way the release needs, and the same build can't lift its own update drain. Stop the daemon from the Freeside menu, update, then start it."
    fi
}

start_daemon_after_update() {
    if operator_stopped_daemon; then echo false; else echo true; fi
}

transaction() {
    local mode=$1 drain_left=false
    forced=false
    rm -f "$operation_dir/outcome" "$operation_dir/error"
    configure_update_transaction freeside-update prod "$(requested destination)" \
        "$release_bundle_id" "$release_daemon_label" "$(dirname "$operation_dir")" \
        "choose Finish Checking in the Freeside menu (or run the install command again)" \
        "Choose Finish Checking in the Freeside menu (or run the install command again)"
    [[ "$destination" == /*/Freeside.app && "$destination" != */AppTranslocation/* ]] ||
        die "Move Freeside to the Applications folder, open it there, then update."
    [[ "$mode" == install || -w "$(dirname "$destination")" ]] ||
        die "This account can't replace $destination. Move Freeside to ~/Applications, then update."
    write_status '{phase: "recovering"}'
    restore_interrupted_install
    resolve_pending_update
    put_back_interrupted_drain
    if [[ "$mode" == resume ]]; then
        if target_is_installed; then
            write_status '{phase: "restarting"}'
            confirm_target_serves
        else
            note_outcome undone
        fi
        return 0
    fi

    write_status '{phase: "verifying"}'
    [[ "$mode" == install ]] || require_newer_than_installed
    assert_destination_replaceable
    verify_release_app "$staged_release" "$(requested team)"
    clear_quarantine "$staged_release"
    select_new_app "$staged_release" "$(requested daemon_digest)" "$operation_dir/drain.stderr"
    write_status '{phase: "checking_database", database: $database}' \
        --arg database "$([[ -e "$db_path" ]] && echo present || echo missing)"
    check_new_daemon_database
    settle_daemon_change
    if [[ "$daemon_unchanged" == false ]]; then
        refuse_foreign_drain
        [[ "$force_from_start" == false ]] || forced=true
        [[ ! -e "$operation_dir/drain-requested" ]] || drain_left=true
        drain_running_daemon "$(requested commit)" "$force_from_start"
        [[ "$drain_requested" == true || "$drain_left" == true ]] || forget_drain
    fi
    if [[ -e "$operation_dir/cancel" ]]; then
        note_outcome canceled
        die "The update was canceled. The installed app and daemon are unchanged."
    fi
    remember_listen_address
    quit_running_app
    checkpoint_update
    replace_installed_app
    forget_drain
    finish_update false "$(start_daemon_after_update)"
    [[ "$(cat "$operation_dir/outcome")" != still_checking ]] || return 0
    confirm_target_serves
}

clear_quarantine() {
    xattr -dr com.apple.quarantine "$1" ||
        echo "freeside-update: the quarantine mark stayed on the release, so macOS may ask before it first opens" >&2
}

remember_listen_address() {
    local address
    address=$(installed_listen_address)
    ! valid_prod_listen "$address" ||
        defaults write "$bundle_id" FreesideDaemonListen -string "$address"
}

reopen_app() {
    [[ -d "$destination" ]] || return 0
    pgrep -f "$running_pattern" >/dev/null 2>&1 || open "$destination" || true
}

readonly drain_left_message="The daemon stopped before this update's drain could be lifted, so it may start no new work when it runs again. Start it from the Freeside menu, then choose Finish Checking. Installing a release with a newer daemon also lifts it."

finish_operation() {
    local rc=$1 outcome message="" pending=false drain_left=false
    configure_update_transaction freeside-update prod "$(requested destination)" \
        "$release_bundle_id" "$release_daemon_label" "$(dirname "$operation_dir")" retry Retry
    outcome=$(cat "$operation_dir/outcome" 2>/dev/null || echo failed)
    [[ ! -s "$operation_dir/error" ]] || message=$(tr -s ' \n' ' ' <"$operation_dir/error")
    if [[ -e "$operation_dir/drain-requested" ]]; then
        if new_daemon_reopened "$destination/Contents/Resources/freesided"; then
            forget_drain
        elif [[ -z "$(daemon_pids)" ]]; then
            drain_left=true
        else
            pending=true
        fi
    fi
    if ((rc != 0)); then
        if [[ -e "$checkpoint_dir" || -L "$checkpoint_dir" || -e "$superseded" || -L "$superseded" ]]; then
            pending=true
        fi
        case "$outcome" in
        serving | ready | installed) outcome=failed ;;
        esac
        message=${message:-"The update stopped unexpectedly (exit $rc). See $operation_dir/operation.log."}
    fi
    message=${message% }
    [[ "$drain_left" == false ]] || message="${message:+$message }$drain_left_message"
    write_status '{phase: "finished", outcome: $outcome, message: $message, recovery_pending: $pending,
        ready: ($outcome == "ready"), blockers: [], stuck: false}' \
        --arg outcome "$outcome" --arg message "$message" --argjson pending "$pending"
    if [[ "$pending" == false ]]; then
        rm -rf "${operation_dir:?}/staged"
    fi
    reopen_app
}

run_locked() {
    local mode=$1 rc=0 child
    rm -f "$operation_dir/cancel" "$status_file"
    write_status '{phase: "starting", outcome: null, message: "", ready: false, recovery_pending: false,
        forced: false, blockers: [], stuck: false, kept: 0}'
    "$helper_dir/freeside-update" --transaction "$mode" "$operation_dir" "$force_from_start" &
    child=$!
    trap 'kill -TERM "$child" 2>/dev/null || true' TERM INT
    wait "$child" || rc=$?
    while kill -0 "$child" 2>/dev/null; do
        rc=0
        wait "$child" || rc=$?
    done
    trap '' TERM INT
    finish_operation "$rc"
    return "$rc"
}

copy_helper() {
    cp "$helper_dir/mac-update-transaction.sh" "$helper_dir/freeside-update" "$1/"
    chmod 700 "$1/freeside-update"
}

hold_operation_lock() {
    trap '' HUP
    exec 9<>"$operation_dir/lock"
    perl -MFcntl=:flock -e 'open(my $lock, "+<&=", 9) or exit 71; exit(flock($lock, LOCK_EX | LOCK_NB) ? 0 : 75)'
}

run_copied_helper() {
    local rc=0
    copy_helper "$operation_dir"
    "$operation_dir/freeside-update" --locked "$1" "$operation_dir" "$2" || rc=$?
    jq -r '"freeside-update: \(.outcome)" + (if .message == "" then "" else ": " + .message end)' \
        "$operation_dir/status.json"
    return "$rc"
}

unfinished_operation() {
    [[ -s "$operation_dir/status.json" ]] &&
        ! jq -e '.phase == "finished" and .recovery_pending == false' "$operation_dir/status.json" >/dev/null
}

install_from_terminal() {
    local confirmed=false force=false app info team state_dir installed_app installed_team rc=0
    while [[ $# -gt 0 ]]; do
        case "$1" in
        --confirm-re-pair) confirmed=true ;;
        --force) force=true ;;
        *) die "unknown argument: $1" ;;
        esac
        shift
    done
    app="$(dirname "$(dirname "$helper_dir")")"
    info="$app/Contents/Info.plist"
    team=$(plist_value "$info" FreesideReleaseTeam) || die "this isn't a published Freeside release"
    state_dir="$HOME/Library/Application Support/Freeside/daemon"
    mkdir -p "$state_dir/release-update"
    chmod 700 "$state_dir" "$state_dir/release-update"
    operation_dir="$state_dir/release-update"
    hold_operation_lock || rc=$?
    if ((rc != 0)); then
        echo "freeside-update: another update is running" >&2
        exit "$rc"
    fi
    if unfinished_operation; then
        echo "freeside-update: settling an earlier update that didn't finish"
        run_copied_helper resume false || true
        ! unfinished_operation || exit 1
    fi
    installed_app="$HOME/Applications/Freeside.app"
    [[ -e "$installed_app" || ! -e /Applications/Freeside.app ]] ||
        installed_app=/Applications/Freeside.app
    [[ "$app" != "$installed_app" ]] || die "this copy is the installed app; run the one from the downloaded release"
    if [[ -e "$installed_app" ]]; then
        installed_team=$(codesign --display --verbose=2 "$installed_app" 2>&1 | sed -n 's/^TeamIdentifier=//p')
        if [[ "$installed_team" != "$team" && "$confirmed" == false ]]; then
            die "$installed_app is signed by team ${installed_team:-unknown} and this release by team $team.
  The Keychain won't give the new app the stored device credential, so you
  will pair this Mac again once, from Freeside > Pair a Device. Database,
  tasks, and settings stay. Run this again with --confirm-re-pair to go on."
        fi
        if [[ "$installed_team" == "$team" ]] &&
            plist_value "$installed_app/Contents/Info.plist" FreesideReleaseTeam >/dev/null; then
            local installed_sequence
            installed_sequence=$(plist_value "$installed_app/Contents/Info.plist" CFBundleVersion) || installed_sequence=0
            (($(plist_value "$info" CFBundleVersion) > installed_sequence)) ||
                die "the installed release $installed_sequence is the same or newer"
        fi
    fi
    rm -rf "${operation_dir:?}/staged"
    rm -f "$operation_dir/force" "$operation_dir/error" "$operation_dir/status.json"
    mkdir "$operation_dir/staged"
    ditto "$app" "$operation_dir/staged/Freeside.app"
    jq -n --arg destination "$installed_app" --arg team "$team" \
        --arg sequence "$(plist_value "$info" CFBundleVersion)" \
        --arg version "$(plist_value "$info" CFBundleShortVersionString)" \
        --arg channel "$(plist_value "$info" FreesideReleaseChannel)" \
        --arg commit "$(plist_value "$info" FreesideBuildCommit)" \
        --arg daemon_build "$(plist_value "$info" FreesideDaemonBuild)" \
        --arg daemon_digest "$(plist_value "$info" FreesideDaemonDigest)" \
        --arg launcher_build "$(plist_value "$info" FreesideLauncherBuild)" \
        '$ARGS.named | .sequence |= tonumber' >"$operation_dir/request.json"
    run_copied_helper install "$force" || rc=$?
    exit "$rc"
}

force_from_start=false
case "${1:-}" in
start | resume)
    [[ $# -eq 2 ]] || exit 64
    use_operation "$2"
    hold_operation_lock
    run_locked "$1" >>"$operation_dir/operation.log" 2>&1
    ;;
install)
    shift
    install_from_terminal "$@"
    ;;
--locked)
    use_operation "$3"
    force_from_start=$4
    run_locked "$2" >>"$operation_dir/operation.log" 2>&1
    ;;
--transaction)
    use_operation "$3"
    force_from_start=$4
    transaction "$2"
    ;;
*)
    echo "usage: freeside-update start|resume <operation-dir> | install [--confirm-re-pair] [--force]" >&2
    exit 64
    ;;
esac
