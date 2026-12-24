#!/usr/bin/env bash
# test-freeside-update.sh — regressions for the published-release updater.
#
# Runs app/scripts/freeside-update.sh against stand-ins for the signing,
# launch, and daemon boundaries, so it needs no Xcode, signing identity, or
# running Freeside, and runs on Linux as well as macOS. The stand-in daemon is
# a small state machine: one that's running drains, one whose bytes differ
# lifts that drain when it starts, and undo-update refuses when told it did.
# The helper pins its own PATH, so the suite runs a copy with that one line
# pointed at the stand-ins.
#
# Cases share nothing, so they run concurrently (FREESIDE_UPDATE_TEST_JOBS,
# default 6).
#
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
HELPER=${FREESIDE_UPDATE_UNDER_TEST:-$SCRIPT_DIR/../app/scripts/freeside-update.sh}
TRANSACTION=$SCRIPT_DIR/../app/scripts/mac-update-transaction.sh

TMP=$(cd "$(mktemp -d)" && pwd -P)
trap 'rm -rf "$TMP"' EXIT
BIN=$TMP/bin
mkdir -p "$BIN" "$TMP/helper"

stub() {
    { printf '#!/usr/bin/env bash\n'; cat; } >"$BIN/$1"
    chmod +x "$BIN/$1"
}

if ! command -v plutil >/dev/null 2>&1; then
    stub plutil <<'STUB'
exec python3 -I - "$@" <<'PY'
import json, plistlib, sys
args = sys.argv[1:]
value = plistlib.load(open(args[-1], "rb"))
try:
    for part in args[1].split("."):
        value = value[int(part)] if isinstance(value, list) else value[part]
except (KeyError, IndexError, ValueError):
    sys.exit(1)
print(json.dumps(value) if args[2] == "json" else value)
PY
STUB
fi
stub xattr <<'STUB'
[[ "$1 $2" == "-dr com.apple.quarantine" ]] && rm -f "$3/quarantined"
STUB
stub ditto <<'STUB'
cp -R "$1" "$2"
STUB
stub stat <<'STUB'
/usr/bin/stat -c %i "$3" 2>/dev/null || /usr/bin/stat -f %i "$3"
STUB
stub codesign <<'STUB'
target=${!#}
bundle=$target
[[ -d "$target" ]] || bundle=${target%/Contents/*}
marks=$bundle
[[ "$target" == "$bundle" ]] || marks=$bundle/daemon
team=$(cat "$marks/team" 2>/dev/null || cat "$bundle/team" 2>/dev/null || echo unknown)
case " $* " in
*" --verify "*)
    [[ ! -e "$marks/bad-signature" ]] || exit 1
    for argument in "$@"; do
        [[ "$argument" != -R=* ]] || [[ "$argument" == *"subject.OU] = \"$team\""* ]] || exit 3
        [[ "$argument" != *" and notarized" || ! -e "$marks/not-notarized" ]] || exit 3
    done
    ;;
*" --requirements "*) printf '# designated => team %s\n' "$team" >&2 ;;
*)
    flags='0x10000(runtime)' architecture='thin (arm64)'
    [[ ! -e "$marks/no-runtime" ]] || flags='0x0(none)'
    [[ ! -e "$marks/wrong-architecture" ]] || architecture='universal (x86_64 arm64e)'
    printf 'Format=app bundle with Mach-O %s\nCodeDirectory v=20500 size=1 flags=%s hashes=1\nTeamIdentifier=%s\n' \
        "$architecture" "$flags" "$team" >&2
    ;;
esac
STUB
stub spctl <<'STUB'
[[ ! -e "${!#}/gatekeeper-rejects" ]]
STUB
stub defaults <<'STUB'
store=$CASE_DIR/defaults-$3
case "$1" in
read) cat "$store" 2>/dev/null ;;
write) if [[ "$4" == -bool ]]; then echo 1 >"$store"; else echo "$5" >"$store"; fi ;;
delete) rm -f "$store" ;;
esac
STUB
stub pgrep <<'STUB'
[[ -e "$CASE_DIR/app-running" ]]
STUB
stub pkill <<'STUB'
echo quit-app >>"$CASE_DIR/steps"
[[ -e "$CASE_DIR/app-will-not-quit" ]] || rm -f "$CASE_DIR/app-running"
STUB
stub lsof <<'STUB'
[[ -e "$CASE_DIR/serving" ]] && echo 4242
STUB
stub sleep <<'STUB'
printf '%s\n' "$1" >>"$CASE_DIR/sleep-args"
count=$(($(cat "$CASE_DIR/sleeps" 2>/dev/null || echo 0) + 1))
echo "$count" >"$CASE_DIR/sleeps"
clock_ms=$(cat "$CASE_DIR/sim-clock-ms" 2>/dev/null || echo 1000000)
delta_ms=$(awk -v s="${1:-0}" 'BEGIN { printf "%.0f\n", s * 1000 }')
echo $((clock_ms + delta_ms)) >"$CASE_DIR/sim-clock-ms"
if [[ -f "$CASE_DIR/on-sleep-$count" ]]; then
    source "$CASE_DIR/on-sleep-$count"
fi
[[ ! -e "$CASE_DIR/clock" ]] || echo $(($(cat "$CASE_DIR/clock") + 400)) >"$CASE_DIR/clock"
((count < 400)) || kill -KILL "$PPID"
STUB
REAL_DATE=$(command -v date)
export REAL_DATE
stub date <<'STUB'
if [[ "$*" != +%s ]]; then
    exec "$REAL_DATE" "$@"
fi
if [[ -e "$CASE_DIR/clock" ]]; then
    cat "$CASE_DIR/clock"
else
    clock_ms=$(cat "$CASE_DIR/sim-clock-ms" 2>/dev/null || echo 1000000)
    echo $((clock_ms / 1000))
fi
STUB
stub curl <<'STUB'
[[ "${!#}" == http://127.0.0.1:7331/health ]] || exit 7
[[ -e "$CASE_DIR/serving" ]] || exit 7
[[ ! -e "$CASE_DIR/drain-on-answer" ]] || touch "$CASE_DIR/drain"
printf '{"version":"%s"}\n' "$(cat "$CASE_DIR/answers-as" 2>/dev/null || cat "$CASE_DIR/serving")"
STUB
REAL_MV=$(command -v mv)
export REAL_MV
stub mv <<'STUB'
"$REAL_MV" "$@" || exit
[[ ! -e "$CASE_DIR/spoil-swapped-app" || "${!#}" != */Freeside.app ]] || touch "${!#}/bad-signature"
[[ ! -e "$CASE_DIR/kill-mid-swap" || "${!#}" != *.install-superseded ]] || { rm "$CASE_DIR/kill-mid-swap"; kill -KILL "$PPID"; }
STUB
stub open <<'STUB'
echo "open $(cat "$1/label")" >>"$CASE_DIR/steps"
touch "$CASE_DIR/app-running"
[[ ! -e "$CASE_DIR/kill-on-open" ]] || { rm "$CASE_DIR/kill-on-open"; kill -KILL "$PPID"; }
if [[ -e "$CASE_DIR/drain" && "$(cat "$1/label")" == new ]]; then
    "$1/Contents/MacOS/FreesideMac" daemon restarted
fi
STUB

cat >"$TMP/FreesideMac" <<'STUB'
#!/usr/bin/env bash
bundle=$(cd "$(dirname "$0")/../.." && pwd)
label=$(cat "$bundle/label")
echo "$label $1 $2" | sed "s|$CASE_DIR||g" >>"$CASE_DIR/steps"
serve() {
    if [[ "$label" == new && -e "$CASE_DIR/new-daemon-fails" ]]; then
        rm -f "$CASE_DIR/serving"
        return
    fi
    sed -n 's/^DAEMON_BUILD=//p' "$bundle/facts" >"$CASE_DIR/serving"
    cksum <"$bundle/Contents/Resources/freesided" >"$CASE_DIR/serving-bytes"
    cmp -s "$CASE_DIR/serving-bytes" "$CASE_DIR/drain" || rm -f "$CASE_DIR/drain"
}
case "$1 $2" in
rename-exclusive*) [[ ! -e "$3" && ! -L "$3" ]] && mv "$2" "$3" ;;
"daemon start")
    [[ "$label" != old || ! -e "$CASE_DIR/old-daemon-start-fails" ]] || exit 1
    serve
    ;;
"daemon stop") rm -f "$CASE_DIR/serving" ;;
"daemon restarted") serve ;;
esac
STUB

cat >"$TMP/freesided" <<'STUB'
#!/usr/bin/env bash
command=$1
action=request
for argument in "$@"; do
    case "$argument" in -force) action=force ;; -cancel) action=cancel ;; -status) action=status ;; esac
done
case "$command" in
check-database)
    echo check-database >>"$CASE_DIR/steps"
    [[ ! -e "$CASE_DIR/review-unapproved" || " $* " != *" -require-review-approval "* ]] || exit 1
    [[ ! -e "$CASE_DIR/database-refused" ]]
    ;;
execution)
    [[ -e "$CASE_DIR/serving" ]] || exit 1
    checking=false executes=true
    [[ ! -e "$CASE_DIR/still-checking" ]] || { checking=true; executes=false; }
    [[ ! -e "$CASE_DIR/new-not-executing" || -e "$CASE_DIR/drain" || ! -e "$CASE_DIR/swapped-in" ]] || executes=false
    printf '{"checking":%s,"executes":%s}\n' "$checking" "$executes"
    ;;
snapshot)
    echo snapshot >>"$CASE_DIR/steps"
    echo checkpoint >"${!#}"
    [[ ! -e "$CASE_DIR/kill-on-snapshot" ]] || { rm "$CASE_DIR/kill-on-snapshot"; kill -KILL "$PPID"; }
    ;;
undo-update)
    echo undo-update >>"$CASE_DIR/steps"
    rc=$(cat "$CASE_DIR/undo-rc" 2>/dev/null || echo 0)
    while [[ $# -gt 0 && "$rc" == 0 ]]; do
        [[ "$1" != -checkpoint ]] || rm -f "$2"
        shift
    done
    exit "$rc"
    ;;
drain)
    [[ "$action" == status ]] || echo "drain $action" >>"$CASE_DIR/steps"
    if [[ ! -e "$CASE_DIR/serving" ]]; then
        echo "freesided: drain: no daemon is running" >&2
        exit 1
    fi
    case "$action" in
    request) cp "$CASE_DIR/serving-bytes" "$CASE_DIR/drain" ;;
    force) cp "$CASE_DIR/serving-bytes" "$CASE_DIR/drain"; rm -f "$CASE_DIR/blocked" ;;
    cancel)
        [[ ! -e "$CASE_DIR/cancel-fails" ]] || exit 1
        [[ ! -e "$CASE_DIR/signal-on-cancel" ]] || { rm "$CASE_DIR/signal-on-cancel"; kill -TERM "$PPID"; }
        rm -f "$CASE_DIR/drain"
        ;;
    status)
        if [[ ! -e "$CASE_DIR/drain" ]]; then
            echo '{"ready":false,"drain":null,"blockers":[]}'
        elif [[ -e "$CASE_DIR/blocked" ]]; then
            echo '{"ready":false,"drain":{},"cordoned_launches_kept":2,"blockers":[{"kind":"run","count":1}],"blocker_details":[{"kind":"run","id":"run-7"}]}'
        else
            [[ ! -e "$CASE_DIR/cancel-when-ready" ]] || touch "$(cat "$CASE_DIR/cancel-when-ready")"
            echo '{"ready":true,"drain":{},"blockers":[]}'
        fi
        ;;
    esac
    ;;
esac
STUB
chmod +x "$TMP/FreesideMac" "$TMP/freesided"

pinned='export PATH=/usr/bin:/bin:/usr/sbin:/sbin'
[[ "$(grep -cxF "$pinned" "$HELPER")" == 1 ]] || {
    echo "test-freeside-update: the helper no longer pins its PATH in the line this suite replaces" >&2
    exit 1
}
awk -v pinned="$pinned" -v stubs="export PATH='$BIN:$PATH'" \
    '{ print ($0 == pinned ? stubs : $0) }' "$HELPER" >"$TMP/helper/freeside-update"
chmod +x "$TMP/helper/freeside-update"
cp "$TRANSACTION" "$TMP/helper/mac-update-transaction.sh"

hex() { printf "%0.s$1" $(seq "$2"); }

make_app() { # <path> <label> <sequence> <daemon build char> <team> [agent args]
    local app=$1 label=$2 sequence=$3 build=$4 team=$5 arguments=${6:-'<string>FreesideMac</string><string>daemon</string><string>exec</string>'}
    local program=Contents/MacOS/FreesideMac
    mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources" "$app/Contents/Library/LaunchAgents"
    echo "$label" >"$app/label"
    echo "$team" >"$app/team"
    echo "DAEMON_BUILD=$(hex "$build" 40)" >"$app/facts"
    touch "$app/Contents/CodeResources"
    cp "$TMP/FreesideMac" "$app/Contents/MacOS/FreesideMac"
    { cat "$TMP/freesided"; echo "# build $build"; } >"$app/Contents/Resources/freesided"
    chmod +x "$app/Contents/Resources/freesided"
    cp "$TMP/helper/"* "$app/Contents/Resources/"
    cat >"$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>ai.freeside.app.macos</string>
<key>CFBundleVersion</key><string>$sequence</string>
<key>CFBundleShortVersionString</key><string>0.2.$sequence</string>
<key>FreesideEnvironment</key><string>prod</string>
<key>FreesideReleaseTeam</key><string>$team</string>
<key>FreesideReleaseChannel</key><string>stable</string>
<key>FreesideBuildCommit</key><string>$(hex "${sequence: -1}" 40)</string>
<key>FreesideDaemonBuild</key><string>$(hex "$build" 40)</string>
<key>FreesideDaemonDigest</key><string>$(hex "$build" 64)</string>
<key>FreesideLauncherBuild</key><string>sha256:$(hex "$build" 64)</string>
</dict></plist>
PLIST
    cat >"$app/Contents/Library/LaunchAgents/ai.freeside.daemon.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>ai.freeside.daemon</string>
<key>BundleProgram</key><string>$program</string>
<key>ProgramArguments</key><array>$arguments</array>
</dict></plist>
PLIST
}

make_source_app() { # <path> <label> [team]; a source install, which no release key marks
    make_app "$1" "$2" 1 a "${3:-SOURCE0001}" '<string>freesided</string><string>-environment</string><string>prod</string><string>-db</string><string>x</string><string>-state-dir</string><string>y</string><string>-listen</string><string>100.64.0.9:7331</string>'
    sed '/FreesideReleaseTeam/d; /FreesideReleaseChannel/d' "$1/Contents/Info.plist" >"$CASE_DIR/p"
    mv "$CASE_DIR/p" "$1/Contents/Info.plist"
}

write_request() { # <sequence> <build>
    cat >"$OP/request.json" <<JSON
{"destination": "$DEST", "team": "ABCDE12345", "channel": "stable", "sequence": $1,
 "version": "0.2.$1", "commit": "$(hex "${1: -1}" 40)", "daemon_build": "$(hex "$2" 40)",
 "daemon_digest": "$(hex "$2" 64)", "launcher_build": "sha256:$(hex "$2" 64)"}
JSON
}

begin_case() { # <name>; an installed release 5 whose daemon runs, and a staged 6
    CASE=$1
    CASE_DIR=$TMP/case-$(printf '%s' "$1" | tr -c 'a-z0-9' -)
    export CASE_DIR
    export HOME=$CASE_DIR/home
    STATE="$HOME/Library/Application Support/Freeside/daemon"
    OP=$STATE/release-update
    DEST=$HOME/Applications/Freeside.app
    STAGED=$OP/staged/Freeside.app
    mkdir -p "$OP/staged" "$HOME/Applications"
    cp "$TMP/helper/"* "$OP/"
    echo database >"$STATE/freeside.db"
    make_app "$DEST" old 5 a ABCDE12345
    make_app "$STAGED" new 6 b ABCDE12345
    write_request 6 b
    touch "$CASE_DIR/app-running" "$CASE_DIR/steps"
    hex a 40 >"$CASE_DIR/serving"
    cksum <"$DEST/Contents/Resources/freesided" >"$CASE_DIR/serving-bytes"
    echo 1 >"$CASE_DIR/defaults-FreesideLaunchAgentRegistrationCurrent"
    echo "case: $CASE"
}

run_update() {
    RC=0
    "$OP/freeside-update" "${1:-start}" "$OP" >"$CASE_DIR/out" 2>&1 || RC=$?
}

ok() { # <description> <command...>
    local description=$1
    shift
    if "$@"; then
        pass=$((pass + 1))
    else
        fail=$((fail + 1))
        echo "FAIL [$CASE]: $description"
        jq -c . "$OP/status.json" 2>/dev/null | sed 's/^/    | /' || true
        tail -n 12 "$OP/operation.log" 2>/dev/null | sed 's/^/    | /' || true
    fi
}
is() { ok "$1: wanted '$3', got '$2'" test "$2" = "$3"; }
status() { jq -r "$1" "$OP/status.json"; }
label() { cat "$DEST/label" 2>/dev/null || echo none; }
steps() { tr '\n' ',' <"$CASE_DIR/steps"; }
absent() { [[ ! -e "$1" && ! -L "$1" ]]; }
lacks() { ! grep -Fq -- "$1" "$2"; }
unchanged() {
    is "app" "$(label)" old
    is "daemon" "$(cat "$CASE_DIR/serving" 2>/dev/null || echo none)" "$(hex a 40)"
    ok "no drain is left" absent "$CASE_DIR/drain"
    ok "the app is open" test -e "$CASE_DIR/app-running"
    is "not ready" "$(status .ready)" false
}

refused() { # <name> <message> <setup...>
    begin_case "refuses $1"
    local message=$2
    shift 2
    "$@"
    run_update
    is rc "$RC" 1
    is outcome "$(status .outcome)" failed
    ok "it says: $message" grep -Fq -- "$message" "$OP/error"
    is "nothing ran" "$(steps)" ""
    unchanged
}

plist_edit() { sed "s|$1|$2|" "$STAGED/Contents/Info.plist" >"$CASE_DIR/p" && mv "$CASE_DIR/p" "$STAGED/Contents/Info.plist"; }
restage() { rm -r "$STAGED"; make_app "$STAGED" new "$@"; }
older() { restage 4 b ABCDE12345; write_request 4 b; }
other_agent() { restage 6 b ABCDE12345 '<string>FreesideMac</string><string>daemon</string><string>exec</string><string>extra</string>'; }
rename_agent() { sed 's|>ai.freeside.daemon<|>ai.freeside.other<|' "$STAGED/Contents/Library/LaunchAgents/ai.freeside.daemon.plist" >"$CASE_DIR/p" && mv "$CASE_DIR/p" "$STAGED/Contents/Library/LaunchAgents/ai.freeside.daemon.plist"; }
mark() { touch "$STAGED/$1"; }
mark_daemon() { mkdir "$STAGED/daemon" && echo "${2:-}" >"$STAGED/daemon/$1"; }
unstaple() { rm "$STAGED/Contents/CodeResources"; }
foreign_team() { restage 6 b ZZZZZ99999; }
foreign_installed_team() { plist_of_installed 'FreesideReleaseTeam</key><string>ABCDE12345' 'FreesideReleaseTeam</key><string>ZZZZZ99999'; }
plist_of_installed() { sed "s|$1|$2|" "$DEST/Contents/Info.plist" >"$CASE_DIR/p" && mv "$CASE_DIR/p" "$DEST/Contents/Info.plist"; }
install_release() {
    RC=0
    "$CASE_DIR/download/Freeside.app/Contents/Resources/freeside-update" install "$@" >"$CASE_DIR/out" 2>&1 || RC=$?
}

case_installs_a_chosen_release() {
    begin_case 'installs a chosen release'
    run_update
    is rc "$RC" 0
    is app "$(label)" new
    is daemon "$(cat "$CASE_DIR/serving")" "$(hex b 40)"
    is outcome "$(status .outcome)" ready
    is ready "$(status .ready)" true
    is target "$(status '"\(.target.sequence) \(.target.launcher_build)"')" "6 sha256:$(hex b 64)"
    is steps "$(steps)" "check-database,drain request,quit-app,snapshot,open new,new daemon restarted,"
    ok "the checkpoint is gone" absent "$STATE/update-checkpoint"
    ok "the staged copy is gone" absent "$OP/staged"
    ok "the previous app is gone" absent "$DEST.install-superseded"
}

case_refuses_a_broken_signature() {
    refused 'a broken signature' "isn't a notarized app" mark bad-signature
}

case_refuses_an_unnotarized_app() {
    refused 'an unnotarized app' "isn't a notarized app" mark not-notarized
}

case_refuses_an_unstapled_app() {
    refused 'an unstapled app' 'no stapled notarization ticket' unstaple
}

case_refuses_an_app_gatekeeper_rejects() {
    refused 'an app gatekeeper rejects' 'Gatekeeper rejected' mark gatekeeper-rejects
}

case_refuses_another_team() {
    refused 'another team' "isn't a notarized app signed by team ABCDE12345" foreign_team
}

case_refuses_an_app_without_the_hardened_runtime() {
    refused 'an app without the hardened runtime' 'hardened runtime' mark no-runtime
}

case_refuses_another_architecture() {
    refused 'another architecture' "isn't built for Apple silicon" mark wrong-architecture
}

case_refuses_a_daemon_from_another_team() {
    refused 'a daemon from another team' "daemon isn't signed by team ABCDE12345" mark_daemon team ZZZZZ99999
}

case_refuses_a_daemon_without_the_hardened_runtime() {
    refused 'a daemon without the hardened runtime' "daemon was not signed with the hardened runtime" mark_daemon no-runtime
}

case_refuses_a_daemon_for_another_architecture() {
    refused 'a daemon for another architecture' "daemon isn't built for Apple silicon" mark_daemon wrong-architecture
}

case_refuses_a_different_sequence() {
    refused 'a different sequence' 'CFBundleVersion is' restage 7 b ABCDE12345
}

case_refuses_a_different_daemon_build() {
    refused 'a different daemon build' 'FreesideDaemonBuild is' restage 6 c ABCDE12345
}

case_refuses_another_channel() {
    refused 'another channel' 'FreesideReleaseChannel is' plist_edit '>stable<' '>main<'
}

case_refuses_another_tier() {
    refused 'another tier' 'FreesideEnvironment is' plist_edit '>prod<' '>dev<'
}

case_refuses_another_version() {
    refused 'another version' 'CFBundleShortVersionString is' plist_edit '>0.2.6<' '>0.2.7<'
}

case_refuses_another_commit() {
    refused 'another commit' 'FreesideBuildCommit is' plist_edit 'FreesideBuildCommit</key><string>6' 'FreesideBuildCommit</key><string>7'
}

case_refuses_another_daemon_digest() {
    refused 'another daemon digest' 'FreesideDaemonDigest is' plist_edit 'FreesideDaemonDigest</key><string>b' 'FreesideDaemonDigest</key><string>c'
}

case_refuses_another_launcher_build() {
    refused 'another launcher build' 'FreesideLauncherBuild is' plist_edit '>sha256:b' '>sha256:c'
}

case_refuses_another_sealed_team() {
    refused 'another sealed team' 'FreesideReleaseTeam is' plist_edit '>ABCDE12345<' '>ZZZZZ99999<'
}

case_refuses_a_changed_launchagent() {
    refused 'a changed launchagent' "LaunchAgent isn't the one" other_agent
}

case_refuses_a_renamed_launchagent() {
    refused 'a renamed launchagent' "LaunchAgent isn't the one" rename_agent
}

case_refuses_a_translocated_app() {
    refused 'a translocated app' 'Move Freeside to the Applications folder' \
        sed -i.bak "s|\"destination\": \"[^\"]*\"|\"destination\": \"/private/AppTranslocation/d/Freeside.app\"|" "$TMP/case-refuses-a-translocated-app/home/Library/Application Support/Freeside/daemon/release-update/request.json"
}

case_refuses_a_folder_this_account_cannot_write() {
    refused 'a folder this account cannot write' "can't replace" chmod 500 "$TMP/case-refuses-a-folder-this-account-cannot-write/home/Applications"
    chmod 700 "$HOME/Applications"
}

case_refuses_an_older_release() {
    refused 'an older release' "isn't newer than the installed release 5" older
}

case_refuses_an_installed_app_from_another_team() {
    refused 'an installed app from another team' "isn't a release from the same team" foreign_installed_team
}

case_a_failed_database_check_changes_nothing() {
    begin_case 'a failed database check changes nothing'
    touch "$CASE_DIR/database-refused"
    run_update
    is rc "$RC" 1
    is steps "$(steps)" "check-database,"
    unchanged
}

case_an_unapproved_reviewer_keeps_an_executing_daemon() {
    begin_case 'an unapproved reviewer keeps an executing daemon'
    touch "$CASE_DIR/review-unapproved"
    run_update
    is rc "$RC" 1
    is steps "$(steps)" "check-database,"
    unchanged
}

case_a_missing_database_is_reported() {
    begin_case 'a missing database is reported'
    rm "$STATE/freeside.db" "$CASE_DIR/serving"
    run_update
    is database "$(status .database)" missing
    is rc "$RC" 0
    is outcome "$(status .outcome)" ready
}

case_an_identical_daemon_keeps_running() {
    begin_case 'an identical daemon keeps running'
    rm -r "$STAGED"
    make_app "$STAGED" new 6 a ABCDE12345
    write_request 6 a
    touch "$CASE_DIR/review-unapproved"
    run_update
    is rc "$RC" 0
    is outcome "$(status .outcome)" ready
    is app "$(label)" new
    is steps "$(steps)" "check-database,quit-app,open new,"
}

case_an_identical_daemon_with_a_stale_registration_is_refused_while_it_runs() {
    begin_case 'an identical daemon with a stale registration is refused while it runs'
    rm -r "$STAGED" "$CASE_DIR/defaults-FreesideLaunchAgentRegistrationCurrent"
    make_app "$STAGED" new 6 a ABCDE12345
    write_request 6 a
    run_update
    is rc "$RC" 1
    ok "it says why" grep -Fq "can't lift its own update drain" "$OP/error"
    unchanged
}

case_the_same_source_signed_differently_drains() {
    begin_case 'the same source signed differently drains'
    rm -r "$STAGED"
    make_app "$STAGED" new 6 a ABCDE12345
    echo '# another signature' >>"$STAGED/Contents/Resources/freesided"
    write_request 6 a
    run_update
    is rc "$RC" 0
    ok "it drained" grep -Fq 'drain request' "$CASE_DIR/steps"
}

case_another_drain_is_left_alone() {
    begin_case 'another drain is left alone'
    touch "$CASE_DIR/drain"
    run_update
    is rc "$RC" 1
    ok "the drain stays" test -e "$CASE_DIR/drain"
    is steps "$(steps)" "check-database,"
    is app "$(label)" old
}

case_another_drain_stops_a_release_with_the_same_daemon() {
    begin_case 'another drain stops a release with the same daemon'
    restage 6 a ABCDE12345
    write_request 6 a
    touch "$CASE_DIR/drain"
    run_update
    is rc "$RC" 1
    ok "it says why" grep -Fq 'already draining for another update' "$OP/error"
    ok "the drain stays" test -e "$CASE_DIR/drain"
    is app "$(label)" old
}

case_a_drain_that_begins_after_the_swap_is_not_ready() {
    begin_case 'a drain that begins after the swap is not ready'
    restage 6 a ABCDE12345
    write_request 6 a
    touch "$CASE_DIR/drain-on-answer"
    run_update
    is rc "$RC" 1
    is outcome "$(status .outcome)" unconfirmed
    is ready "$(status .ready)" false
}

case_an_app_that_fails_its_check_after_the_swap_is_rolled_back() {
    begin_case 'an app that fails its check after the swap is rolled back'
    touch "$CASE_DIR/spoil-swapped-app"
    run_update
    is rc "$RC" 1
    unchanged
}

case_a_drain_that_cannot_be_canceled_stays_pending() {
    begin_case 'a drain that cannot be canceled stays pending'
    touch "$CASE_DIR/blocked" "$CASE_DIR/cancel-fails"
    echo "touch '$OP/cancel'" >"$CASE_DIR/on-sleep-1"
    run_update
    is rc "$RC" 1
    is pending "$(status .recovery_pending)" true
    ok "the drain is still in force" test -e "$CASE_DIR/drain"
    rm "$CASE_DIR/cancel-fails"
    run_update resume
    is rc "$RC" 0
    is pending "$(status .recovery_pending)" false
    unchanged
}

case_a_blocked_drain_shows_its_blockers_and_cancels() {
    begin_case 'a blocked drain shows its blockers and cancels'
    touch "$CASE_DIR/blocked"
    echo 1000 >"$CASE_DIR/clock"
    echo "cp '$OP/status.json' '$CASE_DIR/waiting'" >"$CASE_DIR/on-sleep-1"
    echo "cp '$OP/status.json' '$CASE_DIR/stuck'; touch '$OP/cancel'" >"$CASE_DIR/on-sleep-4"
    run_update
    is rc "$RC" 1
    is blockers "$(jq -c '[.phase,.blockers,.kept,.stuck]' "$CASE_DIR/waiting")" '["draining",[{"kind":"run","id":"run-7"}],2,false]'
    is stuck "$(jq -r .stuck "$CASE_DIR/stuck")" true
    is outcome "$(status .outcome)" canceled
    is pending "$(status .recovery_pending)" false
    is marker "$(cat "$CASE_DIR/defaults-FreesideLaunchAgentRegistrationCurrent")" 1
    ok "no force was sent" lacks 'drain force' "$CASE_DIR/steps"
    unchanged
}

case_a_cancel_that_meets_a_finished_drain_still_cancels() {
    begin_case 'a cancel that meets a finished drain still cancels'
    echo "$OP/cancel" >"$CASE_DIR/cancel-when-ready"
    run_update
    is rc "$RC" 1
    is outcome "$(status .outcome)" canceled
    is steps "$(steps)" "check-database,drain request,drain cancel,"
    unchanged
}

case_stopping_the_helper_cancels_the_drain() {
    begin_case 'stopping the helper cancels the drain'
    touch "$CASE_DIR/blocked"
    echo "kill -TERM \$(cat '$CASE_DIR/helper-pid')" >"$CASE_DIR/on-sleep-1"
    for poll in $(seq 2 40); do echo '/bin/sleep 0.1' >"$CASE_DIR/on-sleep-$poll"; done
    echo "rm '$CASE_DIR/blocked'" >"$CASE_DIR/on-sleep-41"
    RC=0
    bash -c 'echo $$ >"$1"; exec "$2" start "$3"' _ "$CASE_DIR/helper-pid" "$OP/freeside-update" "$OP" \
        >"$CASE_DIR/out" 2>&1 || RC=$?
    is rc "$RC" 130
    is phase "$(status .phase)" finished
    is pending "$(status .recovery_pending)" false
    is steps "$(steps)" "check-database,drain request,drain cancel,"
    unchanged
}

case_a_second_stop_signal_lets_the_undo_finish() {
    begin_case 'a second stop signal lets the undo finish'
    touch "$CASE_DIR/blocked" "$CASE_DIR/signal-on-cancel"
    echo "kill -TERM \$PPID" >"$CASE_DIR/on-sleep-1"
    run_update
    is rc "$RC" 130
    is steps "$(steps)" "check-database,drain request,drain cancel,"
    is pending "$(status .recovery_pending)" false
    unchanged
}

case_a_confirmed_force_still_waits_for_ready() {
    begin_case 'a confirmed force still waits for ready'
    touch "$CASE_DIR/blocked"
    echo "touch '$OP/force'" >"$CASE_DIR/on-sleep-1"
    run_update
    is rc "$RC" 0
    is forced "$(status .forced)" true
    is outcome "$(status .outcome)" ready
    is steps "$(steps)" "check-database,drain request,drain force,quit-app,snapshot,open new,new daemon restarted,"
}

case_an_operator_stop_is_kept() {
    begin_case 'an operator stop is kept'
    rm "$CASE_DIR/serving" "$CASE_DIR/defaults-FreesideLaunchAgentRegistrationCurrent"
    echo 1 >"$CASE_DIR/defaults-FreesideLaunchAgentOperatorDisabled"
    run_update
    is rc "$RC" 0
    is app "$(label)" new
    is outcome "$(status .outcome)" installed_stopped
    is ready "$(status .ready)" false
    ok "nothing started it" absent "$CASE_DIR/serving"
}

case_a_daemon_that_was_not_running_is_started() {
    begin_case 'a daemon that was not running is started'
    rm "$CASE_DIR/serving"
    run_update
    is rc "$RC" 0
    is outcome "$(status .outcome)" ready
    ok "no checkpoint was needed" lacks snapshot "$CASE_DIR/steps"
}

case_a_new_daemon_that_fails_is_undone() {
    begin_case 'a new daemon that fails is undone'
    touch "$CASE_DIR/new-daemon-fails"
    run_update
    is rc "$RC" 1
    is outcome "$(status .outcome)" undone
    is pending "$(status .recovery_pending)" false
    ok "the database was put back" grep -Fq undo-update "$CASE_DIR/steps"
    unchanged
}

case_a_new_daemon_that_fails_after_its_lift_is_kept() {
    begin_case 'a new daemon that fails after its lift is kept'
    touch "$CASE_DIR/new-daemon-fails"
    echo 3 >"$CASE_DIR/undo-rc"
    run_update
    is rc "$RC" 1
    is outcome "$(status .outcome)" new_build_kept
    is app "$(label)" new
    is ready "$(status .ready)" false
}

case_an_undo_that_fails_keeps_its_recovery_material() {
    begin_case 'an undo that fails keeps its recovery material'
    touch "$CASE_DIR/new-daemon-fails"
    echo 1 >"$CASE_DIR/undo-rc"
    run_update
    is rc "$RC" 1
    is pending "$(status .recovery_pending)" true
    ok "the checkpoint stays" test -e "$STATE/update-checkpoint/freeside.db"
    ok "the previous app stays" test -d "$DEST.install-superseded"
    rm "$CASE_DIR/undo-rc"
    run_update resume
    is outcome "$(status .outcome)" undone
    unchanged
}

stage_same_sources_signed_again() {
    restage 6 a ABCDE12345
    echo '# another signature' >>"$STAGED/Contents/Resources/freesided"
    write_request 6 a
}

case_an_interrupted_undo_finishes_when_both_daemons_share_their_sources() {
    begin_case 'an interrupted undo finishes when both daemons share their sources'
    stage_same_sources_signed_again
    touch "$CASE_DIR/new-daemon-fails" "$CASE_DIR/old-daemon-start-fails"
    run_update
    is rc "$RC" 1
    is app "$(label)" old
    is pending "$(status .recovery_pending)" true
    ok "the previous app is back in place" absent "$DEST.install-superseded"
    rm "$CASE_DIR/old-daemon-start-fails"
    run_update resume
    is outcome "$(status .outcome)" undone
    is pending "$(status .recovery_pending)" false
    unchanged
}

case_a_run_killed_mid_swap_is_undone_when_both_daemons_share_their_sources() {
    begin_case 'a run killed mid-swap is undone when both daemons share their sources'
    stage_same_sources_signed_again
    touch "$CASE_DIR/kill-mid-swap"
    run_update
    is rc "$RC" 137
    is app "$(label)" none
    run_update resume
    is outcome "$(status .outcome)" undone
    is pending "$(status .recovery_pending)" false
    unchanged
}

case_a_daemon_answering_as_another_build_is_not_ready() {
    begin_case 'a daemon answering as another build is not ready'
    hex c 40 >"$CASE_DIR/answers-as"
    run_update
    is rc "$RC" 1
    is outcome "$(status .outcome)" unconfirmed
    is ready "$(status .ready)" false
    is app "$(label)" new
    is sleeps "$(tr '\n' ',' <"$CASE_DIR/sleep-args")" "0.5,0.5,0.5,0.5,0.5,0.5,0.5,0.5,0.5,0.5,5,5,5,5,5,5,5,5,5,5,5,"
    rm "$CASE_DIR/answers-as"
    run_update resume
    is ready "$(status .ready)" true
}

case_confirm_target_serves_detects_a_delayed_health_match_quickly() {
    begin_case 'confirm_target_serves detects a delayed health match quickly'
    hex c 40 >"$CASE_DIR/answers-as"
    echo "rm '$CASE_DIR/answers-as'" >"$CASE_DIR/on-sleep-1"
    run_update
    is rc "$RC" 0
    is outcome "$(status .outcome)" ready
    is ready "$(status .ready)" true
    is sleeps "$(tr '\n' ',' <"$CASE_DIR/sleep-args")" "0.5,"
}

case_confirm_target_serves_backs_off_after_five_seconds() {
    begin_case 'confirm_target_serves backs off after five seconds'
    hex c 40 >"$CASE_DIR/answers-as"
    echo "rm '$CASE_DIR/answers-as'" >"$CASE_DIR/on-sleep-11"
    run_update
    is rc "$RC" 0
    is outcome "$(status .outcome)" ready
    is ready "$(status .ready)" true
    is sleeps "$(tr '\n' ',' <"$CASE_DIR/sleep-args")" "0.5,0.5,0.5,0.5,0.5,0.5,0.5,0.5,0.5,0.5,5,"
}

case_a_quick_drain_clears_on_first_sub_second_retry() {
    begin_case 'a quick drain clears on first sub-second retry'
    touch "$CASE_DIR/blocked"
    echo "rm '$CASE_DIR/blocked'" >"$CASE_DIR/on-sleep-1"
    run_update
    is rc "$RC" 0
    is outcome "$(status .outcome)" ready
    is sleeps "$(tr '\n' ',' <"$CASE_DIR/sleep-args")" "0.5,"
}

case_cancel_drain_with_retries_fast_then_backs_off_on_resume() {
    begin_case 'cancel_drain_with retries fast then backs off on resume'
    touch "$CASE_DIR/blocked" "$CASE_DIR/cancel-fails"
    echo "touch '$OP/cancel'" >"$CASE_DIR/on-sleep-1"
    run_update
    is rc "$RC" 1
    is pending "$(status .recovery_pending)" true
    rm -f "$CASE_DIR/sleeps" "$CASE_DIR/sleep-args" "$CASE_DIR/sim-clock-ms" "$CASE_DIR/on-sleep-1"
    echo "rm '$CASE_DIR/cancel-fails'" >"$CASE_DIR/on-sleep-1"
    run_update resume
    is rc "$RC" 0
    is pending "$(status .recovery_pending)" false
    is sleeps "$(tr '\n' ',' <"$CASE_DIR/sleep-args")" "0.5,"
    unchanged
}

case_cancel_drain_with_honors_the_one_minute_budget() {
    begin_case 'cancel_drain_with honors the one-minute budget'
    touch "$CASE_DIR/blocked" "$CASE_DIR/cancel-fails"
    echo "touch '$OP/cancel'" >"$CASE_DIR/on-sleep-1"
    run_update
    is rc "$RC" 1
    rm -f "$CASE_DIR/sleeps" "$CASE_DIR/sleep-args" "$CASE_DIR/sim-clock-ms" "$CASE_DIR/on-sleep-1"
    run_update resume
    is rc "$RC" 1
    is pending "$(status .recovery_pending)" true
    is sleeps "$(tr '\n' ',' <"$CASE_DIR/sleep-args")" "0.5,0.5,0.5,0.5,0.5,0.5,0.5,0.5,0.5,0.5,5,5,5,5,5,5,5,5,5,5,5,"
}

case_start_checks_that_outlast_the_wait_before_lift_are_undone() {
    begin_case 'start checks that outlast the wait before lift are undone'
    touch "$CASE_DIR/still-checking"
    run_update
    is rc "$RC" 1
    is outcome "$(status .outcome)" undone
    is ready "$(status .ready)" false
    is app "$(label)" old
    ok "locked undo-update ran" grep -Fq undo-update "$CASE_DIR/steps"
}

case_start_checks_that_outlast_the_wait_after_lift_keep_new_build() {
    begin_case 'start checks that outlast the wait after lift keep the new build until ready'
    touch "$CASE_DIR/still-checking"
    echo 3 >"$CASE_DIR/undo-rc"
    run_update
    is rc "$RC" 1
    is outcome "$(status .outcome)" new_build_kept
    is ready "$(status .ready)" false
    is app "$(label)" new
    rm "$CASE_DIR/still-checking"
    run_update resume
    is rc "$RC" 0
    is ready "$(status .ready)" true
}

case_interrupted_executing_release_update_refuses_non_executing_on_resume() {
    begin_case 'interrupted executing release update refuses non-executing on resume'
    touch "$CASE_DIR/kill-on-open"
    run_update
    is pending "$(status .recovery_pending)" true
    ok "checkpoint persisted REQUIRE_EXECUTION=true" grep -Fq 'REQUIRE_EXECUTION=true' "$STATE/update-checkpoint/update.env"
    touch "$CASE_DIR/new-not-executing" "$CASE_DIR/swapped-in"
    "$DEST/Contents/MacOS/FreesideMac" daemon restarted
    run_update resume
    is rc "$RC" 1
    is outcome "$(status .outcome)" undone
    is app "$(label)" old
    unchanged
}

case_a_killed_run_before_the_swap_resumes_to_the_old_app() {
    begin_case 'a killed run before the swap resumes to the old app'
    touch "$CASE_DIR/kill-on-snapshot"
    run_update
    is rc "$RC" 137
    is pending "$(status .recovery_pending)" true
    ok "its drain is still in force" test -e "$CASE_DIR/drain"
    run_update resume
    is outcome "$(status .outcome)" undone
    is marker "$(cat "$CASE_DIR/defaults-FreesideLaunchAgentRegistrationCurrent")" 1
    unchanged
}

case_a_killed_run_after_the_swap_resumes_to_the_new_app() {
    begin_case 'a killed run after the swap resumes to the new app'
    touch "$CASE_DIR/kill-on-open"
    run_update
    is pending "$(status .recovery_pending)" true
    is ready "$(status .ready)" false
    "$DEST/Contents/MacOS/FreesideMac" daemon restarted
    run_update resume
    is rc "$RC" 0
    is outcome "$(status .outcome)" ready
    is app "$(label)" new
}

case_a_second_operation_is_refused_while_one_runs() {
    begin_case 'a second operation is refused while one runs'
    touch "$CASE_DIR/blocked"
    cat >"$CASE_DIR/on-sleep-1" <<HOOK
kill -HUP 0
"$OP/freeside-update" resume "$OP" || echo \$? >"$CASE_DIR/second"
HOOK
    echo 'kill -TERM 0' >"$CASE_DIR/on-sleep-2"
    RC=0
    perl -e 'setpgrp(0, 0) or die; exec @ARGV' "$OP/freeside-update" start "$OP" >"$CASE_DIR/out" 2>&1 || RC=$?
    is "the second run" "$(cat "$CASE_DIR/second" 2>/dev/null)" 75
    is rc "$RC" 130
    is steps "$(steps)" "check-database,drain request,drain cancel,"
    is pending "$(status .recovery_pending)" false
    unchanged
}

stop_while_draining() {
    touch "$CASE_DIR/blocked"
    echo "rm '$CASE_DIR/serving' '$CASE_DIR/blocked'" >"$CASE_DIR/on-sleep-1"
    run_update
    is rc "$RC" 1
    ok "the drain is still recorded" test -e "$CASE_DIR/drain"
    ok "the drain is left" test -e "$OP/drain-requested"
    is pending "$(status .recovery_pending)" false
    ok "it says how to lift it" grep -Fq 'Start it from the Freeside menu, then choose Finish Checking' "$OP/status.json"
}

case_a_drain_outlives_a_daemon_that_stops_until_finish_checking() {
    begin_case 'a drain outlives a daemon that stops, until finish checking'
    stop_while_draining
    run_update resume
    is rc "$RC" 0
    ok "it is still left" test -e "$OP/drain-requested"
    "$DEST/Contents/MacOS/FreesideMac" daemon start
    ok "the same daemon keeps its drain" test -e "$CASE_DIR/drain"
    run_update resume
    is rc "$RC" 0
    is outcome "$(status .outcome)" undone
    ok "nothing is left" absent "$OP/drain-requested"
    is message "$(status .message)" ""
    unchanged
}

case_a_left_drain_does_not_block_a_release_whose_daemon_differs() {
    begin_case 'a left drain does not block a release whose daemon differs'
    stop_while_draining
    make_app "$STAGED" new 7 c ABCDE12345
    write_request 7 c
    run_update
    is rc "$RC" 0
    is outcome "$(status .outcome)" ready
    ok "nothing is left" absent "$OP/drain-requested"
    ok "the new daemon lifted it" absent "$CASE_DIR/drain"
}

case_a_left_drain_survives_an_update_that_fails_before_the_swap() {
    begin_case 'a left drain survives an update that fails before the swap'
    stop_while_draining
    make_app "$STAGED" new 7 c ABCDE12345
    write_request 7 c
    touch "$CASE_DIR/app-running" "$CASE_DIR/app-will-not-quit"
    run_update
    is rc "$RC" 1
    is app "$(label)" old
    ok "the drain is still recorded" test -e "$OP/drain-requested"
    ok "it says how to lift it" grep -Fq 'then choose Finish Checking' "$OP/status.json"
}

case_a_left_drain_survives_a_release_that_cannot_lift_it() {
    begin_case 'a left drain survives a release that cannot lift it'
    stop_while_draining
    make_app "$STAGED" new 7 a ABCDE12345
    write_request 7 a
    run_update
    is rc "$RC" 1
    is app "$(label)" old
    ok "it says why" grep -Fq "can't lift the drain an earlier update left" "$OP/error"
    ok "it is still left" test -e "$OP/drain-requested"
}

case_recovery_never_runs_an_unverified_staged_app() {
    begin_case 'recovery never runs an unverified staged app'
    touch "$DEST/bad-signature" "$STAGED/not-notarized"
    make_source_app "$DEST.install-superseded" source
    run_update resume
    is rc "$RC" 1
    is steps "$(steps)" ""
    is pending "$(status .recovery_pending)" true
    ok "the previous app stays" test -d "$DEST.install-superseded"
    rm "$STAGED/not-notarized"
    run_update resume
    is rc "$RC" 0
    is app "$(label)" source
    is steps "$(steps)" "new rename-exclusive /home/Applications/Freeside.app,new rename-exclusive /home/Applications/Freeside.app.install-superseded,"
}

case_a_release_replaces_a_source_install_only_after_the_re_pair_is_confirmed() {
    begin_case 'a release replaces a source install only after the re-pair is confirmed'
    rm -r "$OP" "$DEST"
    make_source_app "$DEST" old
    make_app "$CASE_DIR/download/Freeside.app" new 6 b ABCDE12345
    touch "$CASE_DIR/download/Freeside.app/quarantined"
    install_release
    is rc "$RC" 1
    ok "it explains the re-pair" grep -Fq 'pair this Mac again once' "$CASE_DIR/out"
    is app "$(label)" old
    install_release --confirm-re-pair
    is rc "$RC" 0
    is app "$(label)" new
    is ready "$(status .ready)" true
    is listen "$(cat "$CASE_DIR/defaults-FreesideDaemonListen")" 100.64.0.9:7331
    ok "the verified app isn't quarantined" absent "$DEST/quarantined"
    install_release
    ok "the same release is refused" grep -Fq 'is the same or newer' "$CASE_DIR/out"
}

case_the_first_release_replaces_a_source_install_of_the_same_team() {
    begin_case 'the first release replaces a source install of the same team'
    rm -r "$OP" "$DEST"
    make_source_app "$DEST" old ABCDE12345
    make_app "$CASE_DIR/download/Freeside.app" new 1 b ABCDE12345
    install_release
    is rc "$RC" 0
    is app "$(label)" new
    is ready "$(status .ready)" true
}

interrupt_a_source_replacement() { # <hook>
    rm -r "$OP" "$DEST"
    make_source_app "$DEST" old
    make_app "$CASE_DIR/download/Freeside.app" new 6 b ABCDE12345
    touch "$CASE_DIR/$1"
    install_release --confirm-re-pair
    is rc "$RC" 137
    is pending "$(status .recovery_pending)" true
    jq '.phase = "replacing"' "$OP/status.json" >"$CASE_DIR/p"
    mv "$CASE_DIR/p" "$OP/status.json"
}

case_running_install_again_undoes_one_stopped_before_the_swap_and_installs() {
    begin_case 'running install again undoes one stopped before the swap and installs'
    interrupt_a_source_replacement kill-on-snapshot
    ok "its drain is still in force" test -e "$CASE_DIR/drain"
    install_release --confirm-re-pair
    is rc "$RC" 0
    ok "it settled the first" grep -Fq 'freeside-update: undone' "$CASE_DIR/out"
    is app "$(label)" new
    is ready "$(status .ready)" true
    ok "no drain is left" absent "$CASE_DIR/drain"
}

case_running_install_again_confirms_one_stopped_after_the_swap() {
    begin_case 'running install again confirms one stopped after the swap'
    interrupt_a_source_replacement kill-on-open
    "$DEST/Contents/MacOS/FreesideMac" daemon restarted
    install_release
    ok "it settled the first" grep -Fq 'freeside-update: ready' "$CASE_DIR/out"
    ok "there is nothing left to install" grep -Fq 'is the same or newer' "$CASE_DIR/out"
    is app "$(label)" new
    is ready "$(status .ready)" true
}

case_a_first_install() {
    begin_case 'a first install'
    rm -r "$OP" "$DEST" "$CASE_DIR/serving" "$STATE/freeside.db"
    make_app "$CASE_DIR/download/Freeside.app" new 6 b ABCDE12345
    install_release
    is rc "$RC" 0
    is app "$(label)" new
    is outcome "$(status .outcome)" ready
}

run_case() {
    pass=0
    fail=0
    "$1"
    echo "$pass $fail" >"$TMP/$1.result"
}

parallel=${FREESIDE_UPDATE_TEST_JOBS:-6}
cases=$(declare -F | awk '$3 ~ /^case_/ { print $3 }')
for case in $cases; do
    while (($(jobs -rp | wc -l) >= parallel)); do
        /bin/sleep 0.1
    done
    (run_case "$case") >"$TMP/$case.log" 2>&1 &
done
wait

passed=0
failed=0
for case in $cases; do
    cat "$TMP/$case.log"
    if read -r pass fail 2>/dev/null <"$TMP/$case.result"; then
        passed=$((passed + pass))
        failed=$((failed + fail))
    else
        echo "FAIL [$case]: it ended without a result"
        failed=$((failed + 1))
    fi
done
echo "$passed passed, $failed failed"
((failed == 0))
