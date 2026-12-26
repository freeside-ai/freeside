#!/usr/bin/env bash
# test-install-mac-app.sh — focused filesystem regressions for the Mac installer.
#
# Issues #464 and #458 pin the restart and ordinary-install state machines:
# crash recovery, swap-and-rollback fault injection, destination guards, and
# the server-URL validator. The ordinary suite uses command stand-ins for the
# build and signing boundaries, so it needs neither Xcode nor a signing
# identity and runs on Linux as well as macOS. URL cases pass through to a real
# Swift toolchain when one is available and report explicit skips otherwise.
# `FREESIDE_TEST_REAL_RENAME=true` uses macOS Swift for the production-exclusive
# rename while keeping the build and signing boundaries stubbed. The two
# mutation cases, which prove the suite catches a broken installer, run only
# without it.
#
# The cases run in groups, up to FREESIDE_SUITE_WORKERS groups at once (default:
# the core count, at most 4; 1 runs them one after another). A group is a
# function whose cases may share state; no case depends on another group's. Each
# group's output prints whole, in source order, followed by the seconds it took,
# and a group that ends before it reports its counts fails the suite.
# CASE_GROUP_SECONDS lists every group with its rough time, which orders the
# groups, longest first.
#
# Exit code: 0 when every assertion passes, 1 otherwise, 2 for a malformed
# FREESIDE_SUITE_WORKERS.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
INSTALLER=${FREESIDE_INSTALLER_UNDER_TEST:-$SCRIPT_DIR/../app/scripts/install-mac-app.sh}
TRANSACTION=$(dirname "$INSTALLER")/mac-update-transaction.sh
MAC_INFO_PLIST=$SCRIPT_DIR/../app/Apps/macOS/Info.plist
XCODE_PROJECT=$SCRIPT_DIR/../app/Freeside.xcodeproj/project.pbxproj
REAL_SWIFT=$(command -v swift || true)
REAL_OPENSSL=$(command -v openssl || true)
export STUB_REAL_SWIFT=$REAL_SWIFT
export STUB_REAL_OPENSSL=$REAL_OPENSSL
STUB_REAL_DATE=$(command -v date)
export STUB_REAL_DATE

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

STUB_BIN=$TMP/bin
mkdir -p "$STUB_BIN"

cat >"$STUB_BIN/uname" <<'STUB'
#!/usr/bin/env bash
printf 'Darwin\n'
STUB

# Faithful stand-in for the plutil operations install-mac-app.sh performs on
# the daemon plist. The real fix (#762) rewrites ProgramArguments in one
# `-replace … -json` call because `-replace ProgramArguments.<N>` inserts at
# the index instead of overwriting it. Real plutil would be more faithful, but
# the harness's synthetic Info.plist files are not valid plists, so its
# CFBundleIdentifier reads must be stubbed; this stub therefore models the
# whole-array replace directly and rejects the index form so a regression to
# it fails loudly here (installer `die`) rather than passing green-but-blind.
cat >"$STUB_BIN/plutil" <<'STUB'
#!/usr/bin/env bash
target=${!#}
[[ -f "$target" ]] || exit 1
case "${1:-}" in
-extract)
    case "$2" in
    CFBundleIdentifier)
        # The stub build writes the ID it was asked for; a seeded fixture
        # without one is a production client.
        built_id=$(sed -n 's/^CFBundleIdentifier=//p' "$target")
        printf '%s\n' "${STUB_BUNDLE_ID:-${built_id:-ai.freeside.app.macos}}"
        ;;
    CFBundleDisplayName | CFBundleName | CFBundleIconName | FreesideEnvironment | \
        FreesideBuildCommit | FreesideDaemonDigest | FreesideDaemonBuild | \
        FreesideLauncherBuild | \
        'com\.apple\.application-identifier' | \
        'com\.apple\.developer\.team-identifier' | keychain-access-groups.* | \
        TeamIdentifier.0 | ApplicationIdentifierPrefix.0 | DeveloperCertificates.* | \
        'Entitlements.com\.apple\.application-identifier' | \
        'Entitlements.com\.apple\.developer\.team-identifier' | \
        Entitlements.keychain-access-groups.*)
        key=${2//\\./.}
        value=$(awk -F= -v key="$key" '
            index($0, key "=") == 1 {
                sub(/^[^=]*=/, "")
                print
                found = 1
                exit
            }
            END { exit(found ? 0 : 1) }
        ' "$target") || exit 1
        if [[ "${4:-}" == -o && "${5:-}" != - ]]; then
            printf '%s' "$value" >"$5"
        else
            printf '%s\n' "$value"
        fi
        exit 0
        ;;
    ProgramArguments)
        awk '
            /<key>ProgramArguments<\/key>/ { p=1; next }
            p && /<array>/ { a=1; next }
            a && /<\/array>/ { exit }
            a { print }
        ' "$target" ;;
    ProgramArguments.*)
        # Model `plutil -extract ProgramArguments.N raw`: print the Nth array
        # string (0-based) decoded to raw and exit non-zero when N is out of
        # range, so the installer's per-element guard and its trailing-index
        # bound behave against the stub as they do against real plutil.
        idx=${2#ProgramArguments.}
        if val=$(awk -v idx="$idx" '
            /<key>ProgramArguments<\/key>/ { p=1; next }
            p && /<array>/ { a=1; next }
            a && /<\/array>/ { a=0 }
            a && /<string>/ {
                if (n == idx+0) {
                    line = $0
                    sub(/^[[:space:]]*<string>/, "", line)
                    sub(/<\/string>[[:space:]]*$/, "", line)
                    print line
                    found = 1
                }
                n++
            }
            END { exit(found ? 0 : 1) }
        ' "$target"); then
            printf '%s\n' "$val"
            exit 0
        fi
        exit 1
        ;;
    EnvironmentVariables.PATH)
        awk '
            /<key>PATH<\/key>/ {
                getline
                sub(/^[[:space:]]*<string>/, "")
                sub(/<\/string>[[:space:]]*$/, "")
                print
                found = 1
                exit
            }
            END { exit(found ? 0 : 1) }
        ' "$target" || exit 1 ;;
    StandardErrorPath | Label)
        awk -v key="<key>$2</key>" '
            index($0, key) {
                getline
                sub(/^[[:space:]]*<string>/, "")
                sub(/<\/string>[[:space:]]*$/, "")
                print
                exit
            }
        ' "$target" ;;
    *) exit 1 ;;
    esac
    exit 0
    ;;
-replace)
    case "$2" in
    ProgramArguments)
        [[ "$3" == -json ]] || exit 1
        inner=${4#\[}
        inner=${inner%\]}
        inner=${inner#\"}
        inner=${inner%\"}
        sep=$'\x1f'
        inner=${inner//'","'/$sep}
        # Model plutil's JSON string decoding for the escapes json_string
        # emits: \\ and \" (default: the char after the backslash), plus the
        # control-character shortcuts \n \t \r \b \f. A single left-to-right
        # pass, so an escaped backslash binds one backslash, not two. The rare
        # \uXXXX form (only for control bytes a realistic path never carries)
        # is not modelled. Without this the stub would not detect a regression
        # that dropped json_string's encoding.
        unescape_json() {
            local s=$1 out='' i c e
            for ((i = 0; i < ${#s}; i++)); do
                c=${s:i:1}
                if [[ "$c" == '\' && $((i + 1)) -lt ${#s} ]]; then
                    ((i++))
                    e=${s:i:1}
                    case "$e" in
                    n) out+=$'\n' ;;
                    t) out+=$'\t' ;;
                    r) out+=$'\r' ;;
                    b) out+=$'\b' ;;
                    f) out+=$'\f' ;;
                    *) out+=$e ;;
                    esac
                else
                    out+=$c
                fi
            done
            printf '%s' "$out"
        }
        new=""
        old_ifs=$IFS
        IFS=$sep
        for el in $inner; do
            new+="		<string>$(unescape_json "$el")</string>"$'\n'
        done
        IFS=$old_ifs
        STUB_NEW="$new" awk '
            /<key>ProgramArguments<\/key>/ { print; p=1; next }
            p && /<array>/ { print; printf "%s", ENVIRON["STUB_NEW"]; s=1; p=0; next }
            s && /<\/array>/ { print; s=0; next }
            s { next }
            { print }
        ' "$target" >"$target.tmp" && mv "$target.tmp" "$target"
        exit 0
        ;;
    StandardErrorPath)
        escaped=$(printf '%s' "$4" | sed 's/[\\&|]/\\&/g')
        sed "s|__FREESIDE_STDERR_PATH__|$escaped|" "$target" >"$target.tmp"
        mv "$target.tmp" "$target"
        exit 0
        ;;
    Label)
        [[ "$3" == -string ]] || exit 1
        STUB_VALUE="$4" awk '
            /<key>Label<\/key>/ { print; getline; print "\t<string>" ENVIRON["STUB_VALUE"] "</string>"; next }
            { print }
        ' "$target" >"$target.tmp" && mv "$target.tmp" "$target"
        exit 0
        ;;
    CFBundleDisplayName | CFBundleName | FreesideEnvironment | FreesideBuildCommit | \
        FreesideDaemonDigest | FreesideDaemonBuild | FreesideLauncherBuild)
        # The synthetic Info.plist is key=value lines; -replace inserts or
        # overwrites, as real plutil does.
        [[ "$3" == -string ]] || exit 1
        { grep -v "^$2=" "$target" || true; printf '%s=%s\n' "$2" "$4"; } >"$target.tmp"
        mv "$target.tmp" "$target"
        exit 0
        ;;
    *) exit 1 ;;
    esac
    ;;
esac
exit 1
STUB

cat >"$STUB_BIN/codesign" <<'STUB'
#!/usr/bin/env bash
target=${!#}
case " $* " in
*" --verify "*)
    count_file="${STUB_CASE_DIR:?}/codesign-verify-count"
    count=0
    [[ ! -f "$count_file" ]] || read -r count <"$count_file"
    count=$((count + 1))
    printf '%s\n' "$count" >"$count_file"
    if [[ -n "${STUB_INTERLOPER_DEST:-}" ]]; then
        mkdir -p "$STUB_INTERLOPER_DEST"
        printf 'foreign contents\n' >"$STUB_INTERLOPER_DEST/marker"
    fi
    if [[ -n "${STUB_INTERLOPER_ON_VERIFY_DEST:-}" && \
        "$target" == "$STUB_INTERLOPER_ON_VERIFY_DEST" ]]; then
        /bin/mv "$target" "$STUB_CASE_DIR/displaced-staged-app"
        mkdir -p "$target"
        printf 'rollback interloper\n' >"$target/marker"
        exit 1
    fi
    if [[ -n "${STUB_FAIL_VERIFY_CALL:-}" && \
        "$count" -eq "$STUB_FAIL_VERIFY_CALL" ]]; then
        exit 1
    fi
    [[ ! -e "$target/.invalid-signature" ]]
    ;;
*" --display --entitlements :- "*)
    cat "$target/Contents/entitlements.fixture"
    ;;
*" --display "*)
    # A sidecar file gives one binary its own requirement, so a case can
    # make the installed helper's differ from the new one's.
    requirement='identifier "ai.freeside.app.macos"'
    [[ ! -f "$target.designated" ]] || requirement=$(cat "$target.designated")
    printf '# designated => %s\n' "$requirement" >&2
    ;;
*" --force --sign "*)
    printf 'called\n' >"${STUB_CASE_DIR:?}/codesign-sign-called"
    printf '%s\n' "$*" >>"$STUB_CASE_DIR/codesign-sign-calls"
    if [[ -d "$target/Contents" ]]; then
        previous=''
        entitlements=''
        for argument in "$@"; do
            if [[ "$previous" == --entitlements ]]; then
                entitlements=$argument
                break
            fi
            previous=$argument
        done
        [[ -n "$entitlements" ]] || exit 1
        cp "$entitlements" "$target/Contents/entitlements.fixture"
        if [[ -n "${STUB_CODESIGN_DROP_ENTITLEMENTS:-}" ]]; then
            sed 's/^keychain-access-groups.0=.*/keychain-access-groups.0=WRONGTEAM0.ai.freeside.app.macos/' \
                "$target/Contents/entitlements.fixture" \
                >"$target/Contents/entitlements.fixture.tmp"
            mv "$target/Contents/entitlements.fixture.tmp" \
                "$target/Contents/entitlements.fixture"
        fi
    fi
    ;;
*) exit 1 ;;
esac
STUB

cat >"$STUB_BIN/xcodebuild" <<'STUB'
#!/usr/bin/env bash
printf 'called\n' >"${STUB_CASE_DIR:?}/xcodebuild-called"
printf '%s\n' "$@" >"$STUB_CASE_DIR/xcodebuild-args"
if [[ -n "${STUB_BUILD_SUCCEEDS:-}" ]]; then
    built_app="$STUB_CASE_DIR/Build/Build/Products/Release/FreesideMac.app"
    mkdir -p "$built_app/Contents/MacOS"
    printf 'new client\n' >"$built_app/Contents/marker"
    cp "$STUB_APP_EXECUTABLE" "$built_app/Contents/MacOS/FreesideMac"
    mkdir -p "$built_app/Contents/Library/LaunchAgents"
    cp "$STUB_AGENT_TEMPLATE" \
        "$built_app/Contents/Library/LaunchAgents/ai.freeside.daemon.plist"
    team_id=''
    bundle_id=ai.freeside.app.macos
    icon_name=AppIcon
    for argument in "$@"; do
        case "$argument" in
        DEVELOPMENT_TEAM=*) team_id=${argument#DEVELOPMENT_TEAM=} ;;
        FREESIDE_MAC_BUNDLE_ID=*) bundle_id=${argument#FREESIDE_MAC_BUNDLE_ID=} ;;
        FREESIDE_MAC_APP_ICON_NAME=*) icon_name=${argument#FREESIDE_MAC_APP_ICON_NAME=} ;;
        esac
    done
    # The project defaults, or the installer's overrides, as a real build
    # binds them; a Release build binds CFBundleName to
    # $(FREESIDE_MAC_DISPLAY_NAME), "Freeside".
    printf 'CFBundleIdentifier=%s\nCFBundleIconName=%s\nCFBundleName=Freeside\n' \
        "$bundle_id" "$icon_name" >"$built_app/Contents/Info.plist"
    signed_team=${STUB_SIGNED_TEAM_ID:-$team_id}
    signed_application=${STUB_SIGNED_APPLICATION_ID:-$signed_team.$bundle_id}
    signed_group=${STUB_SIGNED_KEYCHAIN_GROUP:-$signed_application}
    cat >"$built_app/Contents/entitlements.fixture" <<EOF
com.apple.application-identifier=$signed_application
com.apple.developer.team-identifier=$signed_team
keychain-access-groups.0=$signed_group
EOF
    profile_team=${STUB_PROFILE_TEAM_ID:-$team_id}
    profile_prefix=${STUB_PROFILE_APPLICATION_PREFIX:-$profile_team}
    profile_application=${STUB_PROFILE_APPLICATION_ID:-$profile_prefix.$bundle_id}
    profile_group=${STUB_PROFILE_KEYCHAIN_GROUP:-$profile_application}
    profile_team_entitlement=${STUB_PROFILE_TEAM_ENTITLEMENT:-$profile_team}
    profile_certificate=${STUB_PROFILE_CERTIFICATE:-Zml4dHVyZSBjZXJ0aWZpY2F0ZQ==}
    cat >"$built_app/Contents/embedded.provisionprofile" <<EOF
TeamIdentifier.0=$profile_team
ApplicationIdentifierPrefix.0=$profile_prefix
DeveloperCertificates.0=$profile_certificate
Entitlements.com.apple.application-identifier=$profile_application
Entitlements.com.apple.developer.team-identifier=$profile_team_entitlement
Entitlements.keychain-access-groups.0=$profile_group
EOF
    if [[ -n "${STUB_PROFILE_KEYCHAIN_GROUP_1:-}" ]]; then
        printf 'Entitlements.keychain-access-groups.1=%s\n' \
            "$STUB_PROFILE_KEYCHAIN_GROUP_1" >>"$built_app/Contents/embedded.provisionprofile"
    fi
    if [[ -n "${STUB_PROFILE_CERTIFICATE_1:-}" ]]; then
        printf 'DeveloperCertificates.1=%s\n' \
            "$STUB_PROFILE_CERTIFICATE_1" >>"$built_app/Contents/embedded.provisionprofile"
    fi
    if [[ -n "${STUB_INTERLOPER_AFTER_BUILD:-}" ]]; then
        mkdir -p "$STUB_INTERLOPER_AFTER_BUILD/Contents"
        printf 'interloper after build\n' >"$STUB_INTERLOPER_AFTER_BUILD/Contents/marker"
        printf 'fixture\n' >"$STUB_INTERLOPER_AFTER_BUILD/Contents/Info.plist"
        touch "$STUB_INTERLOPER_AFTER_BUILD/.invalid-signature"
        stat -f %i "$STUB_INTERLOPER_AFTER_BUILD" >"$STUB_CASE_DIR/after-build-interloper-inode"
    fi
    exit 0
fi
exit 42
STUB

# The daemon build records its arguments and GOFLAGS, then "builds" by
# copying the case's freesided fixture to the -o path. STUB_GO_FAILS makes it
# fail as a compile error would.
cat >"$STUB_BIN/go" <<'STUB'
#!/usr/bin/env bash
if [[ "${1:-}" == run && "${!#}" == ./cmd/freeside-launcher-build ]]; then
    [[ "${GOFLAGS-unset}" == "" && "${GOWORK-unset}" == off ]] || exit 1
    printf '%s\n' "sha256:6666666666666666666666666666666666666666666666666666666666666666"
    exit 0
fi
printf '%s\n' "$@" >"${STUB_CASE_DIR:?}/go-args"
printf '%s\n' "${GOFLAGS-unset}" >"$STUB_CASE_DIR/go-goflags"
printf '%s\n' "${GOWORK-unset}" >"$STUB_CASE_DIR/go-gowork"
printf 'go build\n' >>"$STUB_CASE_DIR/install-steps"
if [[ -n "${STUB_GO_FAILS:-}" ]]; then
    echo 'stub compile error' >&2
    exit 1
fi
previous=''
for argument in "$@"; do
    if [[ "$previous" == -o ]]; then
        cp "$STUB_CASE_DIR/freesided" "$argument"
        exit 0
    fi
    previous=$argument
done
exit 1
STUB

cat >"$STUB_BIN/git" <<'STUB'
#!/usr/bin/env bash
case " $* " in
*" rev-parse HEAD ") printf '%s\n' "${STUB_GIT_HEAD:-1111111111111111111111111111111111111111}" ;;
*" status --porcelain ") printf '%s' "${STUB_GIT_STATUS:-}" ;;
*" log -1 --no-show-signature --format=%H HEAD -- daemon ")
    printf '%s\n' "${STUB_GIT_DAEMON_COMMIT:-4444444444444444444444444444444444444444}"
    ;;
*" status --porcelain --untracked-files=all -- daemon ") printf '%s\n' "${STUB_GIT_STATUS:-}" | grep '^.. daemon/' || true ;;
*) exit 1 ;;
esac
STUB

# No case runs the installed client, so pgrep finds nothing unless
# STUB_APP_RUNNING says the app will not quit. The stand-in records the
# call, which marks when the installer reached its quit step.
cat >"$STUB_BIN/pgrep" <<'STUB'
#!/usr/bin/env bash
printf 'pgrep\n' >>"$STUB_CASE_DIR/install-steps"
[[ -n "${STUB_APP_RUNNING:-}" ]]
STUB

cat >"$STUB_BIN/pkill" <<'STUB'
#!/usr/bin/env bash
exit 0
STUB

# The drain wait and the quit loop sleep between polls; the suite does not.
# STUB_TERM_ON_SLEEP interrupts the installer at its first sleep instead,
# and STUB_TERM_ON_SLEEP_NUMBER at that numbered sleep.
cat >"$STUB_BIN/sleep" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$1" >>"$STUB_CASE_DIR/sleep-args"
clock_ms_file=$STUB_CASE_DIR/sim-clock-ms
clock_ms=1000000
[[ ! -f "$clock_ms_file" ]] || read -r clock_ms <"$clock_ms_file"
delta_ms=$(awk -v s="${1:-0}" 'BEGIN { printf "%.0f\n", s * 1000 }')
printf '%s\n' "$((clock_ms + delta_ms))" >"$clock_ms_file"
[[ -z "${STUB_TERM_ON_SLEEP:-}" ]] || kill -TERM "$PPID"
if [[ -n "${STUB_TERM_ON_SLEEP_NUMBER:-}" ]]; then
    count_file=$STUB_CASE_DIR/sleep-count
    count=0
    [[ ! -f "$count_file" ]] || read -r count <"$count_file"
    count=$((count + 1))
    printf '%s\n' "$count" >"$count_file"
    ((count != STUB_TERM_ON_SLEEP_NUMBER)) || kill -TERM "$PPID"
fi
exit 0
STUB

cat >"$STUB_BIN/date" <<'STUB'
#!/usr/bin/env bash
if [[ "$*" != +%s ]]; then
    exec "$STUB_REAL_DATE" "$@"
fi
clock=$STUB_CASE_DIR/clock
if [[ -f "$clock" ]]; then
    count_file=$STUB_CASE_DIR/clock-count
    count=0
    [[ ! -f "$count_file" ]] || read -r count <"$count_file"
    count=$((count + 1))
    printf '%s\n' "$count" >"$count_file"
    total=$(wc -l <"$clock")
    ((count <= total)) || count=$total
    sed -n "${count}p" "$clock"
    exit 0
fi
clock_ms_file=$STUB_CASE_DIR/sim-clock-ms
clock_ms=1000000
[[ ! -f "$clock_ms_file" ]] || read -r clock_ms <"$clock_ms_file"
printf '%s\n' "$((clock_ms / 1000))"
STUB

cat >"$STUB_BIN/log-drain-lift" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' 'time=2026-12-14T14:17:31.000Z level=INFO msg="lifted the update drain a previous build requested" build=sha256:22' \
    >>"$STUB_CASE_DIR/home/Library/Application Support/Freeside/daemon/freesided.log"
STUB

cat >"$STUB_BIN/open" <<'STUB'
#!/usr/bin/env bash
printf 'open %s\n' "$*" >>"$STUB_CASE_DIR/install-steps"
[[ -z "${STUB_LIFTS_ON_OPEN:-}" ]] || log-drain-lift
STUB

cat >"$STUB_BIN/lsof" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_CASE_DIR/lsof-calls"
if [[ -f "$STUB_CASE_DIR/daemon-pids-at" ]]; then
    clock_ms=1000000
    [[ ! -f "$STUB_CASE_DIR/sim-clock-ms" ]] || read -r clock_ms <"$STUB_CASE_DIR/sim-clock-ms"
    elapsed=$((clock_ms / 1000 - 1000))
    pids=""
    while read -r threshold rest; do
        [[ -n "$threshold" ]] || continue
        if ((elapsed >= threshold)); then
            pids=$rest
        fi
    done <"$STUB_CASE_DIR/daemon-pids-at"
    [[ -n "$pids" ]] || exit 1
    printf '%s\n' $pids
    exit 0
fi
[[ -f "$STUB_CASE_DIR/daemon-pids" ]] || exit 1
calls=$(wc -l <"$STUB_CASE_DIR/lsof-calls")
total=$(wc -l <"$STUB_CASE_DIR/daemon-pids")
((calls <= total)) || calls=$total
pids=$(sed -n "${calls}p" "$STUB_CASE_DIR/daemon-pids")
[[ -n "$pids" ]] || exit 1
printf '%s\n' $pids
STUB

cat >"$STUB_BIN/ditto" <<'STUB'
#!/usr/bin/env bash
cp -R "$1" "$2"
STUB

# STUB_MARKER_SET makes the registration marker read as set.
cat >"$STUB_BIN/defaults" <<'STUB'
#!/usr/bin/env bash
phase=before-build
[[ -e "${STUB_CASE_DIR:?}/xcodebuild-called" ]] && phase=after-build
printf '%s %s\n' "$phase" "$*" >>"$STUB_CASE_DIR/defaults-calls"
printf 'defaults %s\n' "$1" >>"$STUB_CASE_DIR/install-steps"
if [[ "$1" == read && "${3:-}" == FreesideDaemonListen ]]; then
    [[ -n "${STUB_RELEASE_LISTEN:-}" ]] || exit 1
    printf '%s\n' "$STUB_RELEASE_LISTEN"
    exit 0
fi
if [[ "$1" == read ]]; then
    [[ -n "${STUB_MARKER_SET:-}" ]] || exit 1
    printf '1\n'
fi
exit 0
STUB

cat >"$STUB_BIN/stat" <<'STUB'
#!/usr/bin/env bash
if [[ "${1:-}" == -f && "${2:-}" == %i ]]; then
    if /usr/bin/stat -f %i "$3" >/dev/null 2>&1; then
        exec /usr/bin/stat -f %i "$3"
    fi
    exec /usr/bin/stat -c %i "$3"
fi
exec /usr/bin/stat "$@"
STUB

cat >"$STUB_BIN/mv" <<'STUB'
#!/usr/bin/env bash
source=$1
destination=$2
if [[ -n "${STUB_REPLACE_BEFORE_ASIDE:-}" && \
    "$source" == "$STUB_REPLACE_BEFORE_ASIDE" && \
    "$destination" == "$source.install-superseded" ]]; then
    /bin/mv "$source" "$STUB_CASE_DIR/displaced-valid-before-aside"
    mkdir -p "$source/Contents"
    printf 'interloper before aside\n' >"$source/Contents/marker"
    printf 'fixture\n' >"$source/Contents/Info.plist"
    touch "$source/.invalid-signature"
    "$(dirname "$0")/stat" -f %i "$source" >"$STUB_CASE_DIR/pre-aside-interloper-inode"
fi
if [[ -n "${STUB_INTERLOPER_AFTER_ASIDE:-}" && \
    "$destination" == "$source.install-superseded" ]]; then
    /bin/mv "$source" "$destination"
    case "$STUB_INTERLOPER_AFTER_ASIDE" in
    directory)
        mkdir -p "$source"
        printf 'foreign directory\n' >"$source/marker"
        ;;
    *) exit 64 ;;
    esac
    exit 0
fi
/bin/mv "$@"
rc=$?
if [[ "$rc" -eq 0 && -n "${STUB_TERM_AFTER_MV_SOURCE:-}" && \
    "$source" == "$STUB_TERM_AFTER_MV_SOURCE" ]]; then
    kill -TERM "$PPID"
fi
exit "$rc"
STUB

cat >"$STUB_BIN/security" <<'STUB'
#!/usr/bin/env bash
case "${1:-}" in
find-identity)
    if [[ -n "${FREESIDE_MAC_SIGNING_IDENTITY:-}" && \
        "$FREESIDE_MAC_SIGNING_IDENTITY" != - && \
        ! "$FREESIDE_MAC_SIGNING_IDENTITY" =~ ^[0-9A-Fa-f]{40}$ ]]; then
        printf '  1) 1111111111111111111111111111111111111111 "%s"\n' \
            "$FREESIDE_MAC_SIGNING_IDENTITY"
    fi
    exit 0
    ;;
find-certificate)
    if [[ " $* " == *" -a "* && " $* " == *" -Z "* ]]; then
        printf 'SHA-1 hash: 1111111111111111111111111111111111111111\n'
    fi
    printf '%s\n' "${STUB_SIGNER_CERTIFICATE:-fixture certificate}"
    ;;
cms)
    while [[ $# -gt 0 ]]; do
        if [[ "$1" == -i && $# -ge 2 ]]; then
            cat "$2"
            exit
        fi
        shift
    done
    exit 1
    ;;
*) exit 1 ;;
esac
STUB

cat >"$STUB_BIN/openssl" <<'STUB'
#!/usr/bin/env bash
if [[ "${1:-}" == base64 ]]; then
    [[ -n "${STUB_REAL_OPENSSL:-}" ]] || exit 1
    exec "$STUB_REAL_OPENSSL" "$@"
fi
certificate=$(cat)
case " $* " in
*" -outform DER "*)
    previous=''
    output=''
    for argument in "$@"; do
        if [[ "$previous" == -out ]]; then
            output=$argument
            break
        fi
        previous=$argument
    done
    [[ -n "$output" ]] || exit 1
    printf '%s' "$certificate" >"$output"
    ;;
*) printf '    organizationalUnitName = ABCDE12345\n' ;;
esac
STUB

if [[ "${FREESIDE_TEST_REAL_RENAME:-false}" != true ]]; then
    cat >"$STUB_BIN/swift" <<'STUB'
#!/usr/bin/env bash
# The recovery invocation is: swift -e <program> <source> <destination>.
program=$2
case "$program" in
*renamex_np*RENAME_EXCL*) ;;
*'import Foundation'*)
    [[ -n "${STUB_REAL_SWIFT:-}" ]] || exit 65
    exec "$STUB_REAL_SWIFT" "$@"
    ;;
*) exit 65 ;;
esac
source=$3
destination=$4
if [[ -n "${STUB_REPLACE_RENAME_SOURCE:-}" && \
    ! -e "${STUB_CASE_DIR:?}/source-replaced" ]]; then
    touch "$STUB_CASE_DIR/source-replaced"
    mv "$source" "$STUB_CASE_DIR/displaced-valid-recovery"
    mkdir -p "$source/Contents"
    printf 'foreign replacement\n' >"$source/Contents/marker"
    printf 'fixture\n' >"$source/Contents/Info.plist"
    touch "$source/.invalid-signature"
fi
if [[ -n "${STUB_RENAME_INTERLOPER_DEST:-}" ]]; then
    mkdir -p "$STUB_RENAME_INTERLOPER_DEST"
    printf 'foreign at rename\n' >"$STUB_RENAME_INTERLOPER_DEST/marker"
fi
[[ ! -e "$destination" && ! -L "$destination" ]] || exit 1
mv "$source" "$destination"
if [[ -n "${STUB_INTERLOPER_AFTER_QUARANTINE:-}" && \
    "$destination" == *.install-rejected ]]; then
    mkdir -p "$STUB_INTERLOPER_AFTER_QUARANTINE/Contents"
    printf 'interloper after quarantine\n' >"$STUB_INTERLOPER_AFTER_QUARANTINE/Contents/marker"
    printf 'fixture\n' >"$STUB_INTERLOPER_AFTER_QUARANTINE/Contents/Info.plist"
    touch "$STUB_INTERLOPER_AFTER_QUARANTINE/.invalid-signature"
fi
if [[ -n "${STUB_KILL_AFTER_RENAME:-}" ]]; then
    kill -KILL "$PPID"
fi
STUB
fi

chmod +x "$STUB_BIN"/*

STUB_AGENT_TEMPLATE=$TMP/ai.freeside.daemon.plist
export STUB_AGENT_TEMPLATE
# Mirror the shipped bundle plist (app/Apps/macOS/LaunchAgents/…): the same
# reused `__FREESIDE_STATE_DIR__/freeside.db` db token and one string per line,
# so the fixture exercises the real template shape rather than a divergent one.
cat >"$STUB_AGENT_TEMPLATE" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>ai.freeside.daemon</string>
	<key>BundleProgram</key>
	<string>Contents/Resources/freesided</string>
	<key>ProgramArguments</key>
	<array>
		<string>freesided</string>
		<string>-environment</string>
		<string>__FREESIDE_ENVIRONMENT__</string>
		<string>-db</string>
		<string>__FREESIDE_STATE_DIR__/freeside.db</string>
		<string>-state-dir</string>
		<string>__FREESIDE_STATE_DIR__</string>
		<string>-listen</string>
		<string>127.0.0.1:7331</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>/usr/bin:/bin:/usr/sbin:/sbin</string>
	</dict>
	<key>KeepAlive</key>
	<true/>
	<key>AbandonProcessGroup</key>
	<true/>
	<key>ExitTimeOut</key>
	<integer>60</integer>
	<key>StandardErrorPath</key>
	<string>__FREESIDE_STDERR_PATH__</string>
	<key>ProcessType</key>
	<string>Standard</string>
</dict>
</plist>
PLIST

# The daemon stand-in every case bundles. drain records its action
# and answers as STUB_DRAIN says: absent (the default) refuses as freesided
# does with no daemon running, unsupported fails as a daemon older than the
# drain command does, and running answers -status with the next line of
# $STUB_CASE_DIR/drain-statuses, repeating the last. STUB_TERM_ON_CANCEL makes
# the first cancel act as one a second interrupt killed: it signals the
# installer and fails. snapshot writes a fixed checkpoint, or fails with
# STUB_SNAPSHOT_FAILS. undo-update records its arguments, refuses as a held
# daemon lock for its first STUB_UNDO_LOCKED calls, then exits with
# STUB_UNDO_RC and, on 0, deletes the checkpoint as freesided does.
# execution records its arguments in execution-calls and, with
# STUB_EXECUTION=running, records its step and answers with the next line of
# $STUB_CASE_DIR/execution-statuses, repeating the last. Unset, it fails as a
# daemon without the route does.
STUB_DAEMON=$TMP/freesided-stub
cat >"$STUB_DAEMON" <<'STUB'
#!/usr/bin/env bash
case "${1:-}" in
snapshot)
    printf 'snapshot\n' >>"$STUB_CASE_DIR/install-steps"
    [[ -z "${STUB_SNAPSHOT_FAILS:-}" ]] || exit 1
    (
        umask 077
        printf 'checkpoint\n' >"${!#}"
    )
    exit 0
    ;;
undo-update)
    printf '%s\n' "$*" >>"$STUB_CASE_DIR/undo-calls"
    printf 'undo-update\n' >>"$STUB_CASE_DIR/install-steps"
    calls=$(wc -l <"$STUB_CASE_DIR/undo-calls")
    if ((calls <= ${STUB_UNDO_LOCKED:-0})); then
        echo "freesided undo-update: undo-update: stop the daemon first (lock is held)" >&2
        exit 1
    fi
    rc=${STUB_UNDO_RC:-0}
    if [[ "$rc" -eq 0 ]]; then
        while [[ $# -gt 0 ]]; do
            [[ "$1" != -checkpoint ]] || rm -f "$2"
            shift
        done
        echo "restored the database"
    else
        echo "freesided undo-update: refused" >&2
    fi
    exit "$rc"
    ;;
execution)
    printf '%s\n' "$*" >>"$STUB_CASE_DIR/execution-calls"
    if [[ "${STUB_EXECUTION:-}" != running ]]; then
        echo 'freesided: control call /execution-pause: 404 page not found' >&2
        exit 1
    fi
    printf 'execution %s\n' "$2" >>"$STUB_CASE_DIR/install-steps"
    calls=$(wc -l <"$STUB_CASE_DIR/execution-calls")
    total=$(wc -l <"$STUB_CASE_DIR/execution-statuses")
    ((calls <= total)) || calls=$total
    sed -n "${calls}p" "$STUB_CASE_DIR/execution-statuses"
    exit 0
    ;;
check-database)
    printf '%s\n' "$@" >>"$STUB_CASE_DIR/check-database-args"
    step=check-database
    for argument in "$@"; do
        [[ "$argument" != -require-review-approval ]] || step="check-database review"
    done
    printf '%s\n' "$step" >>"$STUB_CASE_DIR/install-steps"
    if [[ "$step" == "check-database review" && "${STUB_REVIEW_APPROVAL:-}" == refused ]]; then
        echo "freesided check-database: this build's reviewer configuration is not approved by every active trust profile" >&2
        exit 1
    fi
    exit "${STUB_CHECK_DATABASE_RC:-0}"
    ;;
drain)
    action=request
    for argument in "$@"; do
        case "$argument" in
        -force) action=force ;;
        -cancel) action=cancel ;;
        -status) action=status ;;
        esac
    done
    printf '%s\n' "$*" >>"$STUB_CASE_DIR/drain-calls"
    printf 'drain %s\n' "$action" >>"$STUB_CASE_DIR/install-steps"
    case "${STUB_DRAIN:-absent}" in
    absent)
        if [[ "$action" == status && -f "$STUB_CASE_DIR/new-daemon-started" &&
            -z "${STUB_NEW_DAEMON_EXITS:-}" ]]; then
            if [[ -n "${STUB_REOPEN_AFTER_POLLS:-}" ]]; then
                count_file=$STUB_CASE_DIR/reopen-status-count
                count=0
                [[ ! -f "$count_file" ]] || read -r count <"$count_file"
                count=$((count + 1))
                printf '%s\n' "$count" >"$count_file"
                if ((count <= STUB_REOPEN_AFTER_POLLS)); then
                    echo "freesided: drain: $3.daemon.lock is held, but its daemon has published no control address yet" >&2
                    exit 1
                fi
            fi
            printf '{"ready":true,"drain":null,"blockers":[]}\n'
            exit 0
        fi
        echo "freesided: drain: no daemon is running on $3; there is nothing to drain" >&2
        exit 1
        ;;
    starting)
        echo "freesided: drain: $3.daemon.lock is held, but its daemon has published no control address yet" >&2
        exit 1
        ;;
    checking)
        echo 'freesided: drain: this daemon is still running its start-up checks; try again once they finish' >&2
        exit 1
        ;;
    unsupported)
        echo 'freesided: control call /update-drain: 404 page not found' >&2
        exit 1
        ;;
    running)
        if [[ "$action" == cancel && -n "${STUB_TERM_ON_CANCEL:-}" &&
            ! -f "$STUB_CASE_DIR/cancel-interrupted" ]]; then
            : >"$STUB_CASE_DIR/cancel-interrupted"
            kill -TERM "$PPID"
            exit 130
        fi
        if [[ "$action" != status ]]; then
            printf '{"ready":false,"drain":null,"blockers":[]}\n'
            exit 0
        fi
        count_file=$STUB_CASE_DIR/drain-status-count
        count=0
        [[ ! -f "$count_file" ]] || read -r count <"$count_file"
        count=$((count + 1))
        printf '%s\n' "$count" >"$count_file"
        total=$(wc -l <"$STUB_CASE_DIR/drain-statuses")
        ((count <= total)) || count=$total
        answer=$(sed -n "${count}p" "$STUB_CASE_DIR/drain-statuses")
        [[ "$answer" != unanswered-after-lift ]] || log-drain-lift
        if [[ "$answer" == unanswered* ]]; then
            echo "freesided: drain: $3.daemon.lock is held, but its daemon has published no control address yet" >&2
            exit 1
        fi
        printf '%s\n' "$answer"
        exit 0
        ;;
    esac
    exit 64
    ;;
esac
exit 0
STUB
chmod +x "$STUB_DAEMON"

# The app executable every stub bundle carries, for the installer's
# `FreesideMac daemon start|stop`. It records which app ran it (the bundle's
# marker says old or new client) and fails a start with STUB_APP_START_RC.
# When the new app runs `daemon start`, it records new-daemon-started; with
# STUB_NEW_DAEMON_EXITS set, it also appends a bind error to the tier's
# freesided.log.
STUB_APP_EXECUTABLE=$TMP/FreesideMac-stub
export STUB_APP_EXECUTABLE
cat >"$STUB_APP_EXECUTABLE" <<'STUB'
#!/usr/bin/env bash
app=old
grep -Fq 'new client' "$(dirname "$0")/../marker" && app=new
printf '%s app %s %s\n' "$app" "$1" "$2" >>"$STUB_CASE_DIR/install-steps"
record_new_daemon_start() {
    : >"$STUB_CASE_DIR/new-daemon-started"
    if [[ -n "${STUB_NEW_DAEMON_EXITS:-}" ]]; then
        local display_name state_root
        display_name=$(sed -n 's/^CFBundleDisplayName=//p' "$(dirname "$0")/../Info.plist")
        state_root="${FREESIDE_MAC_STATE_ROOT:-$HOME/Library/Application Support/${display_name:-Freeside}}"
        printf 'freesided: listen tcp 100.64.0.1:7331: bind: address already in use\n' \
            >>"$state_root/daemon/freesided.log"
    fi
}
if [[ "$2" == start && -n "${STUB_APP_START_RC:-}" ]]; then
    echo "action=start registration=enabled health=unreachable error=timeout"
    if [[ "$app" == new && "$STUB_APP_START_RC" -eq 4 ]]; then
        record_new_daemon_start
    fi
    exit "$STUB_APP_START_RC"
fi
if [[ "$app" == new && "$2" == start ]]; then
    record_new_daemon_start
fi
echo "action=$2 registration=enabled health=reachable"
STUB
chmod +x "$STUB_APP_EXECUTABLE"

pass=0
fail=0
skip=0
CASE=''
CASE_DIR=''
OUT=''
RC=0

begin_case() {
    CASE=$1
    CASE_DIR=$TMP/case-$2
    mkdir -p "$CASE_DIR/Applications" "$CASE_DIR/home"
    cp "$STUB_DAEMON" "$CASE_DIR/freesided"
    export STUB_CASE_DIR=$CASE_DIR
    unset STUB_BUNDLE_ID
    unset STUB_INTERLOPER_DEST
    unset STUB_INTERLOPER_ON_VERIFY_DEST
    unset STUB_RENAME_INTERLOPER_DEST
    unset STUB_REPLACE_RENAME_SOURCE
    unset STUB_KILL_AFTER_RENAME
    unset STUB_INTERLOPER_AFTER_QUARANTINE
    unset STUB_BUILD_SUCCEEDS
    unset STUB_RELEASE_LISTEN
    unset STUB_INTERLOPER_AFTER_BUILD
    unset STUB_REPLACE_BEFORE_ASIDE
    unset STUB_INTERLOPER_AFTER_ASIDE
    unset STUB_TERM_AFTER_MV_SOURCE
    unset STUB_FAIL_VERIFY_CALL
    unset STUB_SIGNING_IDENTITY
    unset STUB_SIGNED_TEAM_ID
    unset STUB_SIGNED_APPLICATION_ID
    unset STUB_SIGNED_KEYCHAIN_GROUP
    unset STUB_PROFILE_TEAM_ID
    unset STUB_PROFILE_APPLICATION_PREFIX
    unset STUB_PROFILE_APPLICATION_ID
    unset STUB_PROFILE_KEYCHAIN_GROUP
    unset STUB_PROFILE_KEYCHAIN_GROUP_1
    unset STUB_PROFILE_TEAM_ENTITLEMENT
    unset STUB_PROFILE_CERTIFICATE
    unset STUB_PROFILE_CERTIFICATE_1
    unset STUB_SIGNER_CERTIFICATE
    unset STUB_CODESIGN_DROP_ENTITLEMENTS
    unset STUB_GO_FAILS
    unset STUB_GIT_HEAD
    unset STUB_GIT_STATUS
    unset STUB_GIT_DAEMON_COMMIT
    unset STUB_DRAIN
    unset STUB_MARKER_SET
    unset STUB_TERM_ON_SLEEP
    unset STUB_TERM_ON_SLEEP_NUMBER
    unset STUB_TERM_ON_CANCEL
    unset STUB_APP_RUNNING
    unset STUB_CHECK_DATABASE_RC
    unset STUB_REVIEW_APPROVAL
    unset STUB_SNAPSHOT_FAILS
    unset STUB_UNDO_LOCKED
    unset STUB_UNDO_RC
    unset STUB_APP_START_RC
    unset STUB_NEW_DAEMON_EXITS
    unset STUB_REOPEN_AFTER_POLLS
    unset STUB_EXECUTION
    unset STUB_LIFTS_ON_OPEN
    unset FREESIDE_MAC_REOPEN_TIMEOUT
    unset RUN_STATE_ROOT
    echo "case: $CASE"
}

report_failure() {
    fail=$((fail + 1))
    echo "FAIL [$CASE]: $*"
    printf '%s\n' "$OUT" | sed 's/^/    | /'
}

# The ordinary prod install, confirmed as a script must confirm it.
run_installer() {
    run_installer_raw --prod --daemon-path "$CASE_DIR/freesided" "$@"
}

run_dev_installer() {
    run_installer_raw dev --daemon-path "$CASE_DIR/freesided"
}

# The ordinary prod install with no --daemon-path, so the installer builds
# freesided itself.
run_built_installer() {
    run_installer_raw --prod "$@"
}

sha256_of() {
    if command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{ print $1 }'
    else
        sha256sum "$1" | awk '{ print $1 }'
    fi
}

run_installer_raw() {
    set +e
    OUT=$(PATH="$STUB_BIN:$PATH" \
        CLANG_MODULE_CACHE_PATH="$TMP/swift-module-cache" \
        FREESIDE_MAC_INSTALL_DIR="$CASE_DIR/Applications" \
        FREESIDE_MAC_BUILD_DIR="$CASE_DIR/Build" \
        FREESIDE_MAC_SIGNING_IDENTITY="${STUB_SIGNING_IDENTITY-Test Identity}" \
        FREESIDE_MAC_STATE_ROOT="${RUN_STATE_ROOT:-}" \
        HOME="$CASE_DIR/home" \
        bash "$INSTALLER" "$@" 2>&1 </dev/null)
    RC=$?
    set -e
}

assert_rc() {
    if [[ "$RC" -eq "$1" ]]; then
        pass=$((pass + 1))
    else
        report_failure "expected rc=$1, got rc=$RC"
    fi
}

assert_contains() {
    case "$OUT" in
    *"$1"*) pass=$((pass + 1)) ;;
    *) report_failure "output does not contain: $1" ;;
    esac
}

assert_omits() {
    case "$OUT" in
    *"$1"*) report_failure "output unexpectedly contains: $1" ;;
    *) pass=$((pass + 1)) ;;
    esac
}

assert_exists() {
    if [[ -e "$1" || -L "$1" ]]; then
        pass=$((pass + 1))
    else
        report_failure "expected path to exist: $1"
    fi
}

assert_file_contains() {
    local path=$1
    local text=$2
    if [[ -f "$path" ]] && grep -Fq -- "$text" "$path"; then
        pass=$((pass + 1))
    else
        report_failure "expected $path to contain: $text"
    fi
}

assert_file_omits() {
    local path=$1
    local text=$2
    if [[ -f "$path" ]] && ! grep -Fq -- "$text" "$path"; then
        pass=$((pass + 1))
    else
        report_failure "expected $path to omit: $text"
    fi
}

assert_absent() {
    if [[ -e "$1" || -L "$1" ]]; then
        report_failure "expected path to be absent: $1"
    else
        pass=$((pass + 1))
    fi
}

assert_steps() {
    local expected
    expected=$(printf '%s\n' "$@")
    if [[ "$(cat "$CASE_DIR/install-steps" 2>/dev/null)" == "$expected" ]]; then
        pass=$((pass + 1))
    else
        report_failure "install steps:"$'\n'"$(cat "$CASE_DIR/install-steps" 2>/dev/null)"$'\n'"want:"$'\n'"$expected"
    fi
}

# Extract the ProgramArguments string vector, one element per line, from a
# templated LaunchAgent plist. Works uniformly on the stubbed and (were the
# harness ever run against it) real plutil output, since both emit standard
# plist XML with one <string> per line inside the array.
program_arguments_of() {
    awk '
        /<key>ProgramArguments<\/key>/ { p = 1; next }
        p && /<array>/ { a = 1; next }
        a && /<\/array>/ { exit }
        a {
            line = $0
            sub(/^[[:space:]]*<string>/, "", line)
            sub(/<\/string>[[:space:]]*$/, "", line)
            print line
        }
    ' "$1"
}

# Pin the whole templated argument vector, not just placeholder absence: the
# #762 defect shipped a doubled 9-element vector, which an omits-only check
# would miss if a placeholder happened to resolve. $1 is the plist; the rest
# are the expected arguments in order.
assert_program_arguments() {
    local path=$1
    shift
    local expected
    expected=$(printf '%s\n' "$@")
    local actual
    actual=$(program_arguments_of "$path")
    if [[ "$actual" == "$expected" ]]; then
        pass=$((pass + 1))
    else
        report_failure "ProgramArguments mismatch in $path"$'\n'"expected:"$'\n'"$expected"$'\n'"actual:"$'\n'"$actual"
    fi
}

# Pin a scalar key's value element, the line after its <key>, so a check on
# `<string>Standard</string>` can't pass on some other key's value. $1 is the
# plist, $2 the key, $3 the expected element (for example
# `<integer>0</integer>`). A missing key reads as an empty value and fails.
assert_plist_value() {
    local path=$1
    local key=$2
    local expected=$3
    local actual
    actual=$(awk -v key="<key>$key</key>" '
        found { sub(/^[[:space:]]+/, ""); sub(/[[:space:]]+$/, ""); print; exit }
        index($0, key) { found = 1 }
    ' "$path")
    if [[ "$actual" == "$expected" ]]; then
        pass=$((pass + 1))
    else
        report_failure "expected $key in $path to be $expected, got: ${actual:-<missing>}"
    fi
}

inode() {
    if stat -f %i "$1" >/dev/null 2>&1; then
        stat -f %i "$1"
    else
        stat -c %i "$1"
    fi
}

make_recovery_app() {
    local path=$1
    mkdir -p "$path/Contents/MacOS"
    printf 'old client\n' >"$path/Contents/marker"
    cp "$STUB_APP_EXECUTABLE" "$path/Contents/MacOS/FreesideMac"
    printf 'fixture\n' >"$path/Contents/Info.plist"
}

assert_inode() {
    local path=$1
    local expected=$2
    local description=$3
    if [[ -e "$path" ]] && [[ "$(inode "$path")" == "$expected" ]]; then
        pass=$((pass + 1))
    else
        report_failure "$description"
    fi
}

run_update_verification_rollback_case() {
    begin_case "update verification failure restores the previous inode" "$1"
    destination=$CASE_DIR/Applications/Freeside.app
    superseded=$destination.install-superseded
    make_recovery_app "$destination"
    old_inode=$(inode "$destination")
    export STUB_BUILD_SUCCEEDS=true
    export STUB_FAIL_VERIFY_CALL=4
    run_installer
    assert_rc 1
    assert_contains "the app failed signature verification: $destination"
    assert_contains "restored the previous install"
    assert_exists "$destination/Contents/marker"
    assert_absent "$superseded"
    assert_inode "$destination" "$old_inode" \
        "verification rollback did not preserve the previous install inode"
}

# Forget what one install run recorded, so a case can install twice and
# assert on the second run alone.
reset_case_records() {
    rm -rf "$CASE_DIR/Build"
    rm -f "$CASE_DIR/install-steps" "$CASE_DIR/defaults-calls" \
        "$CASE_DIR/go-args" "$CASE_DIR/go-goflags" "$CASE_DIR/go-gowork" \
        "$CASE_DIR/xcodebuild-called" \
        "$CASE_DIR/codesign-verify-count" "$CASE_DIR/drain-calls" \
        "$CASE_DIR/drain-status-count" "$CASE_DIR/undo-calls" \
        "$CASE_DIR/new-daemon-started" "$CASE_DIR/lsof-calls" \
        "$CASE_DIR/sleep-args" "$CASE_DIR/sleep-count" \
        "$CASE_DIR/sim-clock-ms" \
        "$CASE_DIR/reopen-status-count"
}

# Install once with the case's daemon, then mark the installed helper as a
# signed copy: signing changes the bytes, so a reinstall that reuses the
# installed helper keeps this line and one that ships a fresh copy loses it.
install_first_generation() {
    run_built_installer
    [[ "$RC" -eq 0 ]] || report_failure "the first install failed"
    printf '# installed signature\n' >>"$destination/Contents/Resources/freesided"
    cp "$destination/Contents/Resources/freesided" "$CASE_DIR/installed-freesided"
    reset_case_records
}

assert_marker_not_deleted() {
    if [[ -f "$CASE_DIR/defaults-calls" ]] &&
        grep -Fq "delete" "$CASE_DIR/defaults-calls"; then
        report_failure "the registration marker was deleted: $(cat "$CASE_DIR/defaults-calls")"
    else
        pass=$((pass + 1))
    fi
}

# Readiness as freesided drain -status prints it. not_ready takes count and
# kind pairs.
not_ready() {
    local blockers='' separator=''
    while [[ $# -gt 0 ]]; do
        blockers+="$separator{\"kind\":\"$2\",\"count\":$1}"
        separator=,
        shift 2
    done
    printf '{"ready":false,"drain":{"since":"2026-11-12T00:00:00Z","forced":false},"blockers":[%s],"as_of":"2026-11-12T00:00:00Z"}' \
        "$blockers"
}

READY='{"ready":true,"drain":{"since":"2026-11-12T00:00:00Z","forced":false},"blockers":[],"as_of":"2026-11-12T00:00:01Z"}'
# The new build's answer once it has started and lifted the drain.
LIFTED='{"ready":true,"drain":null,"blockers":[],"as_of":"2026-11-12T00:01:00Z"}'

drain_statuses() {
    printf '%s\n' "$@" >"$CASE_DIR/drain-statuses"
}

assert_first_drain_call() {
    if [[ "$(head -1 "$CASE_DIR/drain-calls" 2>/dev/null)" == "$1" ]]; then
        pass=$((pass + 1))
    else
        report_failure "first drain call: $(head -1 "$CASE_DIR/drain-calls" 2>/dev/null), want: $1"
    fi
}

assert_sleep_args() {
    local expected actual
    expected=$(printf '%s\n' "$@")
    actual=$(cat "$CASE_DIR/sleep-args" 2>/dev/null || true)
    if [[ "$actual" == "$expected" ]]; then
        pass=$((pass + 1))
    else
        report_failure "sleep args:"$'\n'"$actual"$'\n'"want:"$'\n'"$expected"
    fi
}

# Readiness that names its blockers: not_ready's arguments, then
# blocker_details from kind and id pairs in $DETAILS.
with_details() {
    local readiness entries='' separator='' pair
    readiness=$(not_ready "$@")
    for pair in $DETAILS; do
        entries+="$separator{\"kind\":\"${pair%%=*}\",\"id\":\"${pair#*=}\"}"
        separator=,
    done
    printf '%s,"blocker_details":[%s]}' "${readiness%\}}" "$entries"
}

clock() {
    printf '%s\n' "$@" >"$CASE_DIR/clock"
}

# The update undo (#3108). A changed daemon that drained is checkpointed
# before the swap, and the installer waits a bound for the new build to
# lift the drain. Each case starts from an installed old app and a running
# daemon that drains at once.
begin_update_case() {
    begin_case "$1" "$2"
    destination=$CASE_DIR/Applications/Freeside.app
    state_dir="$CASE_DIR/home/Library/Application Support/Freeside/daemon"
    prod_db=$state_dir/freeside.db
    checkpoint_dir=$state_dir/update-checkpoint
    make_recovery_app "$destination"
    export STUB_BUILD_SUCCEEDS=true
    export STUB_DRAIN=running
    export FREESIDE_MAC_REOPEN_TIMEOUT=10
}

assert_app_is() {
    if [[ "$(cat "$destination/Contents/marker" 2>/dev/null)" == "$1 client" ]]; then
        pass=$((pass + 1))
    else
        report_failure "the app at $destination is not the $1 client"
    fi
}

assert_mode() {
    local mode
    # GNU stat first: its -f reads the file system and succeeds with other
    # output, while BSD stat rejects -c and falls through.
    mode=$(stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1" 2>/dev/null)
    if [[ "$mode" == "$2" ]]; then
        pass=$((pass + 1))
    else
        report_failure "$1 has mode ${mode:-unknown}, want $2"
    fi
}

checkpoint_sha=$(printf 'checkpoint\n' | if command -v shasum >/dev/null 2>&1; then
    shasum -a 256
else
    sha256sum
fi | awk '{ print $1 }')

daemon_pids_seen() {
    printf '%s\n' "$@" >"$CASE_DIR/daemon-pids"
}

assert_lifted_update_failed() {
    assert_rc 1
    assert_contains "the new build had already lifted the update drain, so
  nothing was restored"
    assert_exists "$CASE_DIR/undo-calls"
    assert_app_is new
    assert_absent "$destination.install-superseded"
    assert_absent "$checkpoint_dir"
}

daemon_pids_at() {
    printf '%s\n' "$@" >"$CASE_DIR/daemon-pids-at"
}

assert_update_undone() {
    assert_rc 1
    assert_contains "undid the update: $1"
    assert_app_is old
    assert_absent "$destination.install-superseded"
    assert_absent "$checkpoint_dir"
}

limit_reached="the new freesided did not start and lift the drain within 10 seconds"

begin_interrupted_lifted_update() {
    begin_update_case "$1" "$2"
    export STUB_LIFTS_ON_OPEN=true
    export STUB_TERM_ON_SLEEP=true
    drain_statuses "$READY" unanswered
    daemon_pids_seen 4101
    run_built_installer
    assert_rc 130
    assert_exists "$checkpoint_dir/freeside.db"
    assert_exists "$destination.install-superseded"
    unset STUB_TERM_ON_SLEEP
    reset_case_records
    drain_statuses unanswered
}

stopped_earlier="a previous install stopped before the new freesided reopened"

# A legacy v1 checkpoint (no CHECKPOINT_VERSION or v2 keys) preserves the
# previous still-checking resume path for an update started by an older installer.
begin_interrupted_legacy_update() {
    begin_interrupted_lifted_update "$1" "$2"
    grep -Ev '^(CHECKPOINT_VERSION|NEW_DAEMON_BUILD|REQUIRE_EXECUTION|DATABASE_PATH)=' "$checkpoint_dir/update.env" >"$CASE_DIR/legacy-update.env"
    cp "$CASE_DIR/legacy-update.env" "$checkpoint_dir/update.env"
    export STUB_UNDO_RC=3
}

assert_legacy_update_left_checking() {
    assert_rc 1
    assert_contains "the previous update is installed, and its freesided is still running its
  start checks. Leave it running. This run installed nothing; re-run the installer
  once they finish."
    assert_file_omits "$CASE_DIR/install-steps" "go build"
    assert_file_omits "$CASE_DIR/install-steps" "app daemon"
    assert_absent "$CASE_DIR/undo-calls"
    assert_app_is new
    assert_absent "$destination.install-superseded"
    assert_absent "$checkpoint_dir"
}

assert_extension_ran_to_its_limit() {
    if [[ "$(grep -c 'checking for up to 120s more that it keeps running' <<<"$OUT")" -eq 1 ]]; then
        pass=$((pass + 1))
    else
        report_failure "expected the extension message once"
    fi
    if [[ "$(cat "$CASE_DIR/sim-clock-ms" 2>/dev/null)" == 1120000 ]]; then
        pass=$((pass + 1))
    else
        report_failure "expected watch_update to stop at outer deadline 1120000ms, got $(cat "$CASE_DIR/sim-clock-ms" 2>/dev/null)"
    fi
}

EXECUTES='{"pause":null,"readiness":{"ready":true,"drain":null,"blockers":[]},"executes":true,"checking":false,"restarting":false}'
SERVES_ONLY='{"pause":null,"readiness":{"ready":true,"drain":null,"blockers":[]},"executes":false,"checking":false,"restarting":false}'
CHECKING='{"pause":null,"readiness":{"ready":true,"drain":null,"blockers":[]},"executes":false,"checking":true,"restarting":false}'

execution_statuses() {
    printf '%s\n' "$@" >"$CASE_DIR/execution-statuses"
}

interrupted_installs_cases() {
# The pre-fix installer fails this case: the later build failure leaves the
# valid app stranded under `.install-superseded` instead of restoring it.
begin_case "valid interrupted install is restored before a later build failure" 1
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
make_recovery_app "$superseded"
old_inode=$(inode "$superseded")
run_installer
assert_rc 1
assert_contains "restored an install interrupted before replacement"
assert_contains "build failed"
assert_exists "$destination/Contents/marker"
assert_absent "$superseded"
assert_inode "$destination" "$old_inode" "restored app did not retain the recovery inode"
guard=$destination.install-recovery-guard
rejected=$destination.install-rejected
assert_exists "$guard"
guard_inode=$(inode "$guard")
guarded_inode=$(inode "$destination")
rm "$CASE_DIR/xcodebuild-called"
run_installer
assert_rc 1
assert_contains "validated the recovery-guarded app"
assert_contains "build failed"
assert_inode "$guard" "$guard_inode" "valid guarded startup replaced the recovery guard"
assert_inode "$destination" "$guarded_inode" "valid guarded startup replaced the canonical inode"
rm "$CASE_DIR/xcodebuild-called"
touch "$destination/.invalid-signature"
run_installer
assert_rc 1
assert_contains "guarded recovery left an app that failed signature verification"
assert_absent "$destination"
assert_inode "$guard" "$guard_inode" "invalid quarantine replaced the recovery guard"
assert_absent "$CASE_DIR/xcodebuild-called"
assert_inode "$rejected" "$guarded_inode" "persistent guard did not preserve the later-invalidated inode"
rm -f "$CASE_DIR/xcodebuild-called"
run_installer
assert_rc 1
assert_contains "recovery guard has no app to validate"
assert_absent "$destination"
assert_inode "$guard" "$guard_inode" "fresh guarded install replaced the recovery guard"
assert_exists "$rejected/.invalid-signature"
assert_exists "$CASE_DIR/xcodebuild-called"
assert_inode "$rejected" "$guarded_inode" "fresh guarded install replaced the quarantined inode"

begin_case "guard signature-gates an interloper immediately before swap" 11
destination=$CASE_DIR/Applications/Freeside.app
guard=$destination.install-recovery-guard
mkdir "$guard"
guard_inode=$(inode "$guard")
export STUB_BUILD_SUCCEEDS=true
export STUB_INTERLOPER_AFTER_BUILD=$destination
run_installer
assert_rc 1
assert_contains "recovery guard refused to replace an app that failed signature verification"
interloper_inode=$(cat "$CASE_DIR/after-build-interloper-inode")
assert_absent "$destination.install-superseded"
assert_exists "$CASE_DIR/xcodebuild-called"
assert_inode "$guard" "$guard_inode" "pre-swap guard check replaced the recovery guard"
assert_inode "$destination" "$interloper_inode" "pre-swap guard check replaced the interloper inode"

begin_case "guard revalidates the exact app moved aside" 12
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
guard=$destination.install-recovery-guard
make_recovery_app "$destination"
valid_inode=$(inode "$destination")
mkdir "$guard"
guard_inode=$(inode "$guard")
export STUB_BUILD_SUCCEEDS=true
export STUB_REPLACE_BEFORE_ASIDE=$destination
run_installer
assert_rc 1
assert_contains "recovery-guarded app changed before replacement"
interloper_inode=$(cat "$CASE_DIR/pre-aside-interloper-inode")
assert_absent "$superseded"
assert_inode "$destination" "$interloper_inode" "post-aside validation replaced the interloper inode"
assert_inode "$CASE_DIR/displaced-valid-before-aside" "$valid_inode" \
    "pre-aside injection lost the originally validated inode"
assert_inode "$guard" "$guard_inode" "post-aside validation replaced the recovery guard"

begin_case "invalid recovery app fails closed and remains untouched" 2
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
make_recovery_app "$superseded"
touch "$superseded/.invalid-signature"
old_inode=$(inode "$superseded")
run_installer
assert_rc 1
assert_contains "failed signature verification"
assert_absent "$destination"
assert_absent "$CASE_DIR/xcodebuild-called"
assert_inode "$superseded" "$old_inode" "invalid recovery object was replaced"

begin_case "symlink recovery object fails closed and preserves its target" 3
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
target=$CASE_DIR/foreign-app
make_recovery_app "$target"
ln -s "$target" "$superseded"
run_installer
assert_rc 1
assert_contains "non-bundle recovery object"
assert_absent "$destination"
assert_exists "$superseded"
assert_exists "$target/Contents/marker"
assert_absent "$CASE_DIR/xcodebuild-called"
if [[ -L "$superseded" ]] && [[ "$(readlink "$superseded")" == "$target" ]]; then
    pass=$((pass + 1))
else
    report_failure "recovery symlink or its target changed"
fi

begin_case "foreign recovery bundle fails closed and remains untouched" 4
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
make_recovery_app "$superseded"
old_inode=$(inode "$superseded")
export STUB_BUNDLE_ID=example.foreign.app
run_installer
assert_rc 1
assert_contains "bundle id 'example.foreign.app'"
assert_absent "$destination"
assert_absent "$CASE_DIR/xcodebuild-called"
assert_inode "$superseded" "$old_inode" "foreign recovery object was replaced"

begin_case "interloper during verification preserves both directory entries" 5
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
make_recovery_app "$superseded"
old_inode=$(inode "$superseded")
export STUB_INTERLOPER_DEST=$destination
run_installer
assert_rc 1
assert_contains "something else appeared at $destination"
assert_exists "$destination/marker"
assert_absent "$destination/Contents/marker"
assert_absent "$CASE_DIR/xcodebuild-called"
assert_inode "$superseded" "$old_inode" "interloper check replaced the recovery object"

begin_case "recovery precedes signing identity failure" 6
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
make_recovery_app "$superseded"
old_inode=$(inode "$superseded")
export STUB_SIGNING_IDENTITY=''
run_installer
assert_rc 1
assert_contains "restored an install interrupted before replacement"
assert_contains "no 'Apple Development' signing identity found"
assert_absent "$superseded"
assert_absent "$CASE_DIR/xcodebuild-called"
assert_inode "$destination" "$old_inode" "identity failure did not preserve the restored app inode"

if [[ "${FREESIDE_TEST_REAL_RENAME:-false}" == true ]]; then
    echo "case: rename race injections are covered by the stand-in suite"
else
    begin_case "exclusive rename refuses a last-moment interloper" 7
    destination=$CASE_DIR/Applications/Freeside.app
    superseded=$destination.install-superseded
    make_recovery_app "$superseded"
    old_inode=$(inode "$superseded")
    export STUB_RENAME_INTERLOPER_DEST=$destination
    run_installer
    assert_rc 1
    assert_contains "could not restore the interrupted install"
    assert_exists "$destination.install-recovery-guard"
    assert_exists "$destination/marker"
    assert_absent "$destination/Contents/marker"
    assert_absent "$CASE_DIR/xcodebuild-called"
    assert_inode "$superseded" "$old_inode" "exclusive rename replaced the recovery object"

    begin_case "source replacement is revalidated and rolled back" 8
    destination=$CASE_DIR/Applications/Freeside.app
    superseded=$destination.install-superseded
    make_recovery_app "$superseded"
    old_inode=$(inode "$superseded")
    export STUB_REPLACE_RENAME_SOURCE=true
    run_installer
    assert_rc 1
    assert_contains "changed while it was being restored"
    assert_absent "$destination"
    assert_exists "$superseded/Contents/marker"
    assert_absent "$CASE_DIR/xcodebuild-called"
    assert_inode "$CASE_DIR/displaced-valid-recovery" "$old_inode" \
        "source replacement deleted or replaced the verified inode"

    begin_case "persistent guard re-gates a source swap after SIGKILL" 9
    destination=$CASE_DIR/Applications/Freeside.app
    superseded=$destination.install-superseded
    rejected=$destination.install-rejected
    guard=$destination.install-recovery-guard
    make_recovery_app "$superseded"
    old_inode=$(inode "$superseded")
    export STUB_REPLACE_RENAME_SOURCE=true
    export STUB_KILL_AFTER_RENAME=true
    run_installer
    assert_rc 137
    assert_exists "$destination/.invalid-signature"
    untrusted_inode=$(inode "$destination")
    assert_absent "$superseded"
    assert_exists "$guard"
    unset STUB_REPLACE_RENAME_SOURCE
    unset STUB_KILL_AFTER_RENAME
    export STUB_INTERLOPER_AFTER_QUARANTINE=$destination
    run_installer
    assert_rc 1
    assert_contains "guarded recovery left an app that failed signature verification"
    assert_exists "$destination/.invalid-signature"
    assert_absent "$superseded"
    assert_exists "$guard"
    assert_absent "$CASE_DIR/xcodebuild-called"
    assert_inode "$CASE_DIR/displaced-valid-recovery" "$old_inode" \
        "combined source replacement and SIGKILL lost the verified inode"
    assert_inode "$rejected" "$untrusted_inode" "guarded recovery did not preserve the untrusted inode"
    interloper_inode=$(inode "$destination")
    unset STUB_INTERLOPER_AFTER_QUARANTINE
    run_installer
    assert_rc 1
    assert_contains "$rejected is already occupied"
    assert_exists "$guard"
    assert_absent "$CASE_DIR/xcodebuild-called"
    assert_inode "$destination" "$interloper_inode" "re-gating replaced the canonical interloper"
    assert_inode "$rejected" "$untrusted_inode" "re-gating replaced the first quarantined inode"
fi

begin_case "untrusted replacement is quarantined and backup restored" 10
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
rejected=$destination.install-rejected
make_recovery_app "$destination"
printf 'untrusted replacement\n' >"$destination/Contents/marker"
touch "$destination/.invalid-signature"
make_recovery_app "$superseded"
old_inode=$(inode "$superseded")
untrusted_inode=$(inode "$destination")
run_installer
assert_rc 1
assert_contains "preserved an untrusted interrupted install"
assert_contains "restored an install interrupted before replacement"
assert_absent "$superseded"
assert_inode "$destination" "$old_inode" "known-good backup was not restored to the canonical path"
assert_inode "$rejected" "$untrusted_inode" "untrusted replacement was not preserved in quarantine"

begin_case "first install verification failure removes the replacement" 13
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_FAIL_VERIFY_CALL=4
run_installer
assert_rc 1
assert_contains "the app failed signature verification: $destination"
assert_absent "$destination"
assert_absent "$destination.install-superseded"
assert_absent "$destination.install-staging"

run_update_verification_rollback_case 15

begin_case "signal between update renames restores the previous inode" 16
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_TERM_AFTER_MV_SOURCE=$destination
run_installer
assert_rc 130
assert_contains "restored the previous install"
assert_exists "$destination/Contents/marker"
assert_absent "$superseded"
assert_inode "$destination" "$old_inode" \
    "signal rollback did not preserve the previous install inode"

begin_case "foreign directory appearing after aside survives rollback" 18
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_INTERLOPER_AFTER_ASIDE=directory
run_installer
assert_rc 1
assert_contains "$destination reappeared mid-swap"
assert_contains "something else now occupies $destination"
assert_exists "$destination/marker"
if [[ "$(<"$destination/marker")" == "foreign directory" ]]; then
    pass=$((pass + 1))
else
    report_failure "foreign directory contents did not survive the rollback refusal"
fi
assert_inode "$superseded" "$old_inode" \
    "directory interloper displaced the previous install backup"

begin_case "interloper during rollback preserves the previous install aside" 19
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_INTERLOPER_ON_VERIFY_DEST=$destination
run_installer
assert_rc 1
assert_contains "the app failed signature verification: $destination"
assert_contains "something else now occupies $destination"
assert_exists "$destination/marker"
assert_exists "$CASE_DIR/displaced-staged-app/Contents/marker"
assert_inode "$superseded" "$old_inode" \
    "rollback interloper displaced the previous install backup"

begin_case "dangling destination symlink is refused intact" 20
destination=$CASE_DIR/Applications/Freeside.app
target=$CASE_DIR/missing-target
ln -s "$target" "$destination"
run_installer
assert_rc 1
assert_contains "exists and is not an app bundle"
assert_absent "$CASE_DIR/xcodebuild-called"
if [[ -L "$destination" && "$(readlink "$destination")" == "$target" ]]; then
    pass=$((pass + 1))
else
    report_failure "dangling destination symlink changed"
fi
assert_absent "$target"

begin_case "live destination symlink is refused intact" 21
destination=$CASE_DIR/Applications/Freeside.app
target=$CASE_DIR/live-target
make_recovery_app "$target"
target_inode=$(inode "$target")
ln -s "$target" "$destination"
run_installer
assert_rc 1
assert_contains "exists and is not an app bundle"
assert_absent "$CASE_DIR/xcodebuild-called"
if [[ -L "$destination" && "$(readlink "$destination")" == "$target" ]]; then
    pass=$((pass + 1))
else
    report_failure "live destination symlink changed"
fi
assert_inode "$target" "$target_inode" "live symlink target changed"

begin_case "regular file destination is refused intact" 22
destination=$CASE_DIR/Applications/Freeside.app
printf 'foreign file\n' >"$destination"
entry_inode=$(inode "$destination")
run_installer
assert_rc 1
assert_contains "exists and is not an app bundle"
assert_absent "$CASE_DIR/xcodebuild-called"
assert_inode "$destination" "$entry_inode" "regular destination file changed"

begin_case "foreign bundle identifier is refused intact" 25
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
entry_inode=$(inode "$destination")
export STUB_BUNDLE_ID=example.foreign.app
run_installer
assert_rc 1
assert_contains "holds bundle id 'example.foreign.app'"
assert_absent "$CASE_DIR/xcodebuild-called"
assert_inode "$destination" "$entry_inode" \
    "foreign bundle destination changed"
}

daemon_builds_cases() {
begin_case "without a daemon path the installer builds freesided reproducibly" 26
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_GIT_HEAD=2222222222222222222222222222222222222222
export STUB_GIT_DAEMON_COMMIT=4444444444444444444444444444444444444444
export GOFLAGS=-mod=mod
export GOWORK=/tmp/example.work
run_built_installer
unset GOFLAGS GOWORK
assert_rc 0
checkout_root=$(cd "$(dirname "$INSTALLER")/../.." && pwd)
if [[ "$(cat "$CASE_DIR/go-args" 2>/dev/null)" == "$(printf '%s\n' \
    build -C "$checkout_root/daemon" -trimpath -buildvcs=false \
    -ldflags "-X main.version=4444444444444444444444444444444444444444 -X main.launcherBuild=sha256:6666666666666666666666666666666666666666666666666666666666666666" \
    -o "$CASE_DIR/Build/freesided" ./cmd/freesided)" ]]; then
    pass=$((pass + 1))
else
    report_failure "go arguments: $(cat "$CASE_DIR/go-args" 2>/dev/null)"
fi
if [[ "$(cat "$CASE_DIR/go-goflags" 2>/dev/null)" == "" ]]; then
    pass=$((pass + 1))
else
    report_failure "GOFLAGS reached the daemon build: $(cat "$CASE_DIR/go-goflags" 2>/dev/null)"
fi
if [[ "$(cat "$CASE_DIR/go-gowork" 2>/dev/null)" == "off" ]]; then
    pass=$((pass + 1))
else
    report_failure "GOWORK reached the daemon build: $(cat "$CASE_DIR/go-gowork" 2>/dev/null)"
fi
assert_file_contains "$destination/Contents/Info.plist" \
    "FreesideBuildCommit=2222222222222222222222222222222222222222"
assert_file_contains "$destination/Contents/Info.plist" \
    "FreesideDaemonBuild=4444444444444444444444444444444444444444"
assert_file_contains "$destination/Contents/Info.plist" \
    "FreesideLauncherBuild=sha256:6666666666666666666666666666666666666666666666666666666666666666"
assert_file_omits "$destination/Contents/Info.plist" "-dirty"
assert_file_contains "$destination/Contents/Info.plist" \
    "FreesideDaemonDigest=$(sha256_of "$CASE_DIR/freesided")"
if cmp -s "$CASE_DIR/freesided" "$destination/Contents/Resources/freesided"; then
    pass=$((pass + 1))
else
    report_failure "the bundled freesided is not the built one"
fi
assert_contains "building commit 2222222222222222222222222222222222222222"
assert_contains "daemon build 4444444444444444444444444444444444444444"
assert_contains "launcher build sha256:6666666666666666666666666666666666666666666666666666666666666666"

begin_case "uncommitted changes mark the recorded commit dirty" build-dirty
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_GIT_HEAD=3333333333333333333333333333333333333333
export STUB_GIT_STATUS=' M daemon/main.go'
export STUB_GIT_DAEMON_COMMIT=5555555555555555555555555555555555555555
run_built_installer
assert_rc 0
assert_file_contains "$destination/Contents/Info.plist" \
    "FreesideBuildCommit=3333333333333333333333333333333333333333-dirty"
assert_file_contains "$destination/Contents/Info.plist" \
    "FreesideDaemonBuild=5555555555555555555555555555555555555555-dirty"
assert_file_contains "$CASE_DIR/go-args" \
    "-X main.version=5555555555555555555555555555555555555555-dirty"

begin_case "uncommitted changes outside daemon/ leave the build name clean" build-dirty-app
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_GIT_HEAD=3333333333333333333333333333333333333333
export STUB_GIT_STATUS=$' M app/README.md\n?? daemonless.txt'
export STUB_GIT_DAEMON_COMMIT=5555555555555555555555555555555555555555
run_built_installer
assert_rc 0
assert_file_contains "$destination/Contents/Info.plist" \
    "FreesideBuildCommit=3333333333333333333333333333333333333333-dirty"
assert_file_contains "$destination/Contents/Info.plist" \
    "FreesideDaemonBuild=5555555555555555555555555555555555555555"
assert_file_omits "$destination/Contents/Info.plist" \
    "FreesideDaemonBuild=5555555555555555555555555555555555555555-dirty"

begin_case "a failed daemon build stops before the app build" build-fails
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_GO_FAILS=true
run_built_installer
assert_rc 1
assert_contains "stub compile error"
assert_contains "the freesided build failed"
assert_absent "$CASE_DIR/xcodebuild-called"
assert_inode "$destination" "$old_inode" "a failed daemon build replaced the installed app"
assert_file_omits "$CASE_DIR/install-steps" "drain"

begin_case "daemon path must be absolute" 27
run_installer_raw --daemon-path ./freesided
assert_rc 1
assert_contains "--daemon-path must be absolute"
assert_absent "$CASE_DIR/xcodebuild-called"

begin_case "daemon path must be executable" 28
daemon=$CASE_DIR/not-executable
printf 'not executable\n' >"$daemon"
run_installer_raw --daemon-path "$daemon"
assert_rc 1
assert_contains "--daemon-path is not an executable file"
assert_absent "$CASE_DIR/xcodebuild-called"

begin_case "ad-hoc signing is rejected before building" ad-hoc
export STUB_SIGNING_IDENTITY=-
run_installer
assert_rc 1
assert_contains "ad-hoc signing cannot authorize the Data Protection Keychain access group"
assert_absent "$CASE_DIR/xcodebuild-called"

begin_case "profile authorization mismatch fails before replacement" profile-mismatch
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_PROFILE_KEYCHAIN_GROUP=ABCDE12345.ai.freeside.other
run_installer
assert_rc 1
assert_contains "the profile-authorized Keychain access group"
assert_inode "$destination" "$old_inode" \
    "profile mismatch replaced the existing app"

begin_case "signed macOS application identifier mismatch fails before replacement" signed-app-id-mismatch
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_SIGNED_APPLICATION_ID=ABCDE12345.ai.freeside.other
run_installer
assert_rc 1
assert_contains "the signed application identifier"
assert_inode "$destination" "$old_inode" \
    "signed application identifier mismatch replaced the existing app"

begin_case "profile application identifier mismatch fails before replacement" profile-app-id-mismatch
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_PROFILE_APPLICATION_ID=ABCDE12345.ai.freeside.other
run_installer
assert_rc 1
assert_contains "the profile-authorized application identifier"
assert_inode "$destination" "$old_inode" \
    "profile application identifier mismatch replaced the existing app"

begin_case "profile team entitlement mismatch fails before replacement" profile-team-mismatch
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_PROFILE_TEAM_ENTITLEMENT=ZXCVB67890
run_installer
assert_rc 1
assert_contains "the profile-authorized team identifier"
assert_inode "$destination" "$old_inode" \
    "profile team entitlement mismatch replaced the existing app"

begin_case "profile signer mismatch fails before replacement" profile-signer-mismatch
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_PROFILE_CERTIFICATE=b3RoZXIgY2VydGlmaWNhdGU=
run_installer
assert_rc 1
assert_contains "the selected signing certificate is not authorized"
assert_inode "$destination" "$old_inode" \
    "profile signer mismatch replaced the existing app"

begin_case "profile signer allowlist may match after another certificate" profile-signer-second-entry
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_PROFILE_CERTIFICATE=b3RoZXIgY2VydGlmaWNhdGU=
export STUB_PROFILE_CERTIFICATE_1=Zml4dHVyZSBjZXJ0aWZpY2F0ZQ==
run_installer
assert_rc 0
assert_exists "$destination"

begin_case "malformed profile signer fails before replacement" malformed-profile-signer
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_PROFILE_CERTIFICATE='not base64!'
run_installer
assert_rc 1
assert_contains "the profile has a malformed developer certificate at index 0"
assert_inode "$destination" "$old_inode" \
    "malformed profile signer replaced the existing app"

begin_case "scoped profile wildcards authorize exact signed identifiers" scoped-profile-wildcard
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_PROFILE_APPLICATION_ID='ABCDE12345.ai.freeside.*'
export STUB_PROFILE_KEYCHAIN_GROUP='ABCDE12345.ai.freeside.*'
run_installer
assert_rc 0
assert_exists "$destination"

begin_case "profile group allowlist may match after an unrelated entry" profile-group-second-entry
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_PROFILE_KEYCHAIN_GROUP=com.apple.token
export STUB_PROFILE_KEYCHAIN_GROUP_1='ABCDE12345.ai.freeside.*'
run_installer
assert_rc 0
assert_exists "$destination"

begin_case "legacy App ID prefix is verified independently of team" legacy-prefix
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_PROFILE_APPLICATION_PREFIX=ZXCVB67890
export STUB_PROFILE_APPLICATION_ID=ZXCVB67890.ai.freeside.app.macos
export STUB_PROFILE_KEYCHAIN_GROUP='ZXCVB67890.*'
export STUB_SIGNED_APPLICATION_ID=ZXCVB67890.ai.freeside.app.macos
export STUB_SIGNED_KEYCHAIN_GROUP=ZXCVB67890.ai.freeside.app.macos
run_installer
assert_rc 0
assert_exists "$destination"

begin_case "post-sign entitlement mismatch fails before replacement" entitlement-mismatch
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_CODESIGN_DROP_ENTITLEMENTS=true
run_installer
assert_rc 1
assert_contains "the signed Keychain access group"
assert_inode "$destination" "$old_inode" \
    "post-sign entitlement mismatch replaced the existing app"

begin_case "daemon is bundled and state paths are templated before the final seal" 29
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
run_installer
assert_rc 0
agent=$destination/Contents/Library/LaunchAgents/ai.freeside.daemon.plist
daemon_dir=$CASE_DIR/home/Library/Application\ Support/Freeside/daemon
assert_file_contains "$agent" "Contents/Resources/freesided"
assert_file_contains \
    "$agent" "$CASE_DIR/home/Library/Application Support/Freeside/daemon/freesided.log"
assert_file_omits "$agent" "__FREESIDE_"
# Exact vector: freesided binds its tier, -db, -state-dir, and the fixed
# listener with no surviving placeholder and no doubled positional args (#762).
assert_program_arguments "$agent" \
    freesided \
    -environment prod \
    -db "$daemon_dir/freeside.db" \
    -state-dir "$daemon_dir" \
    -listen 127.0.0.1:7331
# The daemon's PATH holds only system directories: git comes from /usr/bin,
# and the daemon runs the Tailscale CLI by path, never from PATH (#3664).
assert_file_contains "$agent" "<string>/usr/bin:/bin:/usr/sbin:/sbin</string>"
assert_file_contains "$agent" "<string>ai.freeside.daemon</string>"
assert_file_contains "$destination/Contents/Info.plist" "CFBundleIdentifier=ai.freeside.app.macos"
assert_file_contains "$destination/Contents/Info.plist" "FreesideEnvironment=prod"
assert_file_contains "$destination/Contents/Info.plist" "CFBundleDisplayName=Freeside"
assert_file_contains "$destination/Contents/Info.plist" "CFBundleName=Freeside"
assert_file_omits "$destination/Contents/Info.plist" "CFBundleName=FreesideMac"
assert_file_contains "$destination/Contents/Info.plist" "CFBundleIconName=AppIcon"
assert_file_omits "$destination/Contents/Info.plist" "CFBundleIconName=AppIconDev"
assert_file_contains "$CASE_DIR/xcodebuild-args" "FREESIDE_MAC_BUNDLE_ID=ai.freeside.app.macos"
assert_file_contains "$CASE_DIR/xcodebuild-args" "FREESIDE_MAC_APP_ICON_NAME=AppIcon"
assert_file_contains "$destination/Contents/Resources/freesided" "#!/usr/bin/env bash"
assert_absent "$CASE_DIR/go-args"
assert_file_omits "$destination/Contents/Info.plist" "FreesideDaemonBuild"
assert_file_omits "$destination/Contents/Info.plist" "FreesideLauncherBuild"
assert_file_contains "$destination/Contents/Info.plist" \
    "FreesideDaemonDigest=$(sha256_of "$CASE_DIR/freesided")"
assert_exists "$CASE_DIR/codesign-sign-called"
assert_file_contains "$CASE_DIR/xcodebuild-args" "-allowProvisioningUpdates"
assert_file_contains "$CASE_DIR/xcodebuild-args" "CODE_SIGN_STYLE=Automatic"
assert_file_contains "$CASE_DIR/xcodebuild-args" "CODE_SIGN_IDENTITY=Apple Development"
assert_file_contains "$CASE_DIR/xcodebuild-args" "DEVELOPMENT_TEAM=ABCDE12345"
assert_file_omits "$CASE_DIR/xcodebuild-args" "CODE_SIGN_STYLE=Manual"
assert_file_contains "$CASE_DIR/codesign-sign-calls" "--entitlements"
assert_file_contains \
    "$destination/Contents/entitlements.fixture" \
    "keychain-access-groups.0=ABCDE12345.ai.freeside.app.macos"
assert_exists "$destination/Contents/embedded.provisionprofile"
assert_file_contains \
    "$SCRIPT_DIR/../app/Apps/macOS/LaunchAgents/ai.freeside.daemon.plist" \
    "Contents/Resources/freesided"
assert_file_contains \
    "$SCRIPT_DIR/../app/Apps/macOS/LaunchAgents/ai.freeside.daemon.plist" \
    "__FREESIDE_ENVIRONMENT__"
longest_exit_timeout_launchd_honors="<integer>60</integer>"
for agent_plist in ai.freeside.daemon.plist release/ai.freeside.daemon.plist; do
    bundled_agent="$SCRIPT_DIR/../app/Apps/macOS/LaunchAgents/$agent_plist"
    assert_plist_value "$bundled_agent" KeepAlive "<true/>"
    assert_plist_value "$bundled_agent" AbandonProcessGroup "<true/>"
    assert_plist_value "$bundled_agent" ProcessType "<string>Standard</string>"
    assert_plist_value "$bundled_agent" ExitTimeOut "$longest_exit_timeout_launchd_honors"
done
assert_file_omits \
    "$CASE_DIR/defaults-calls" \
    "before-build delete ai.freeside.app.macos FreesideLaunchAgentRegistrationCurrent"
assert_file_contains \
    "$CASE_DIR/defaults-calls" \
    "after-build delete ai.freeside.app.macos FreesideLaunchAgentRegistrationCurrent"

# The installer checks the new daemon against the tier's database, with the
# LaunchAgent's own tier and paths, before it reaches the quit step (#3107).
begin_case "database check runs with the tier's paths before the quit" check-database
destination=$CASE_DIR/Applications/Freeside.app
daemon_dir=$CASE_DIR/home/Library/Application\ Support/Freeside/daemon
mkdir -p "$daemon_dir"
printf 'live database\n' >"$daemon_dir/freeside.db"
export STUB_BUILD_SUCCEEDS=true
run_installer
assert_rc 0
assert_contains "checking the new freesided against a copy of the prod database"
if [[ "$(cat "$CASE_DIR/check-database-args" 2>/dev/null)" == "$(printf '%s\n' \
    check-database -environment prod -db "$daemon_dir/freeside.db" \
    -state-dir "$daemon_dir")" ]]; then
    pass=$((pass + 1))
else
    report_failure "check-database arguments: $(cat "$CASE_DIR/check-database-args" 2>/dev/null)"
fi
if [[ "$(cat "$CASE_DIR/install-steps" 2>/dev/null)" == "$(printf '%s\n' check-database \
    'drain request' pgrep 'defaults read' 'defaults delete' 'new app daemon start' \
    'drain status')" ]]; then
    pass=$((pass + 1))
else
    report_failure "install steps: $(cat "$CASE_DIR/install-steps" 2>/dev/null), want the check before the drain request, quit, and daemon start"
fi
assert_file_contains "$daemon_dir/freeside.db" "live database"

# A failing check stops the update before the quit step and leaves the
# installed app exactly as it was, with nothing staged beside it.
begin_case "failed database check leaves the installed app unchanged" check-database-fails
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
daemon_dir=$CASE_DIR/home/Library/Application\ Support/Freeside/daemon
mkdir -p "$daemon_dir"
printf 'live database\n' >"$daemon_dir/freeside.db"
export STUB_BUILD_SUCCEEDS=true
export STUB_CHECK_DATABASE_RC=1
run_installer
unset STUB_CHECK_DATABASE_RC
assert_rc 1
assert_contains "the new freesided failed its database check; the installed app and daemon are unchanged"
assert_exists "$destination/Contents/marker"
assert_inode "$destination" "$old_inode" "a failed database check replaced the installed app"
assert_absent "$destination.install-staging"
assert_absent "$destination.install-superseded"
assert_file_omits "$CASE_DIR/install-steps" "pgrep"
assert_file_omits "$CASE_DIR/install-steps" "drain"
}

unchanged_daemon_cases() {
begin_case "an unchanged daemon keeps its registration and signed bytes" daemon-unchanged
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_MARKER_SET=true
install_first_generation
run_built_installer
assert_rc 0
assert_contains "freesided is unchanged; leaving the daemon and its registration as they are"
assert_contains "no update checkpoint: the daemon is unchanged and keeps running"
assert_marker_not_deleted
assert_absent "$CASE_DIR/drain-calls"
assert_steps 'go build' 'defaults read' pgrep
assert_absent "$CASE_DIR/new-daemon-started"
if cmp -s "$CASE_DIR/installed-freesided" "$destination/Contents/Resources/freesided"; then
    pass=$((pass + 1))
else
    report_failure "the new bundle's freesided is not the installed one"
fi

# --listen binds prod's Tailscale address, an update without it keeps the
# installed address so the paired iPhone stays reachable, and --listen moves
# it back to loopback (#2083).
begin_case "prod --listen binds a Tailscale address that updates keep" listen-tailscale
destination=$CASE_DIR/Applications/Freeside.app
agent=$destination/Contents/Library/LaunchAgents/ai.freeside.daemon.plist
daemon_dir=$CASE_DIR/home/Library/Application\ Support/Freeside/daemon
export STUB_BUILD_SUCCEEDS=true
for listen in 100.101.102.103:7331 "" 127.0.0.1:7331; do
    if [[ -n "$listen" ]]; then
        run_built_installer --listen "$listen"
    else
        run_built_installer
    fi
    assert_rc 0
    assert_program_arguments "$agent" \
        freesided \
        -environment prod \
        -db "$daemon_dir/freeside.db" \
        -state-dir "$daemon_dir" \
        -listen "${listen:-100.101.102.103:7331}"
    reset_case_records
done

# A release install's sealed LaunchAgent names no address: the app's preference
# does. A source install over it keeps a valid one and warns about any other.
for listen in 100.101.102.103:7331 0.0.0.0:7331 none; do
    begin_case "a source install over a release install reads its listen preference: $listen" \
        "listen-release-${listen//[^0-9a-z]/-}"
    destination=$CASE_DIR/Applications/Freeside.app
    agent=$destination/Contents/Library/LaunchAgents/ai.freeside.daemon.plist
    export STUB_BUILD_SUCCEEDS=true
    install_first_generation
    cp "$SCRIPT_DIR/../app/Apps/macOS/LaunchAgents/release/ai.freeside.daemon.plist" "$agent"
    [[ "$listen" == none ]] || export STUB_RELEASE_LISTEN=$listen
    run_built_installer
    assert_rc 0
    expected=127.0.0.1:7331
    warning="the installed daemon's listen address is not one this installer sets"
    case "$listen" in
    100.*) expected=$listen ;;
    0.*) assert_contains "$warning" ;;
    esac
    [[ "$listen" == 0.* ]] || assert_omits "$warning"
    assert_file_contains "$agent" "<string>$expected</string>"
done

# Each condition alone makes the daemon changed, and so does an install
# that predates the digest key. A changed daemon ships the fresh copy and
# deletes the marker so the new app re-registers it.
for mismatch in digest launch-agent requirement no-key; do
    begin_case "an installed daemon with a different $mismatch counts as changed" \
        "daemon-changed-$mismatch"
    destination=$CASE_DIR/Applications/Freeside.app
    export STUB_BUILD_SUCCEEDS=true
    install_first_generation
    installed_info=$destination/Contents/Info.plist
    case "$mismatch" in
    digest | no-key)
        grep -v '^FreesideDaemonDigest=' "$installed_info" >"$installed_info.tmp"
        mv "$installed_info.tmp" "$installed_info"
        [[ "$mismatch" == no-key ]] ||
            printf 'FreesideDaemonDigest=%064d\n' 0 >>"$installed_info"
        ;;
    launch-agent)
        printf '<!-- an older template -->\n' \
            >>"$destination/Contents/Library/LaunchAgents/ai.freeside.daemon.plist"
        ;;
    requirement)
        printf 'identifier "freesided" and certificate leaf = H"0000"\n' \
            >"$destination/Contents/Resources/freesided.designated"
        ;;
    esac
    run_built_installer
    assert_rc 0
    assert_contains "freesided changed; the daemon restarts on the new build"
    assert_file_contains "$CASE_DIR/defaults-calls" \
        "after-build delete ai.freeside.app.macos FreesideLaunchAgentRegistrationCurrent"
    if cmp -s "$CASE_DIR/freesided" "$destination/Contents/Resources/freesided"; then
        pass=$((pass + 1))
    else
        report_failure "a changed daemon did not ship the freshly built freesided"
    fi
done


prod_db="$CASE_DIR/home/Library/Application Support/Freeside/daemon/freeside.db"
}

drain_waits_cases() {
# A changed daemon drains before anything running is touched: the commits
# print first, the wait names each new set of blockers once, and the
# marker, the quit, and the swap all follow ready. The new app opens even
# without --launch, because the drained daemon holds all work until the new
# build starts (#3106).
begin_case "a changed daemon drains before the swap, then the new app opens" drain-changed
destination=$CASE_DIR/Applications/Freeside.app
prod_db="$CASE_DIR/home/Library/Application Support/Freeside/daemon/freeside.db"
make_recovery_app "$destination"
printf 'FreesideBuildCommit=%s\n' aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa \
    >>"$destination/Contents/Info.plist"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
export STUB_GIT_HEAD=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
drain_statuses "$(not_ready 2 execution_launch)" "$(not_ready 2 execution_launch)" \
    "$(not_ready 1 execution_launch 1 probe)" "$READY" "$READY" "$LIFTED"
run_built_installer
assert_rc 0
assert_steps 'go build' 'drain request' 'drain status' 'drain status' 'drain status' \
    'drain status' 'defaults read' 'defaults delete' pgrep snapshot 'defaults delete' \
    "open $destination" 'drain status' 'drain status'
assert_first_drain_call "drain -db $prod_db"
before_request=${OUT%%requested a drain*}
if [[ "$before_request" != "$OUT" &&
    "$before_request" == *"installed commit: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"* &&
    "$before_request" == *"new commit: bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"* ]]; then
    pass=$((pass + 1))
else
    report_failure "both commits must print before the drain request"
fi
if [[ "$(grep -c 'waiting for the daemon to drain: 2 execution_launch$' <<<"$OUT")" -eq 1 ]]; then
    pass=$((pass + 1))
else
    report_failure "an unchanged set of blockers must print once"
fi
assert_contains "waiting for the daemon to drain: 1 execution_launch, 1 probe"
assert_contains "the daemon is drained and ready to restart"
assert_contains "opening the new app, which restarts the drained daemon on the new build"
assert_contains "checkpointed the prod database"
assert_contains "the new freesided started and lifted the drain; removed the checkpoint and the previous app"
assert_absent "$(dirname "$prod_db")/update-checkpoint"
assert_absent "$destination.install-superseded"
assert_file_omits "$CASE_DIR/drain-calls" "-cancel"
assert_file_omits "$CASE_DIR/defaults-calls" " write "
assert_omits "keep running across the update"
if cmp -s "$CASE_DIR/freesided" "$destination/Contents/Resources/freesided"; then
    pass=$((pass + 1))
else
    report_failure "the drained install did not ship the new freesided"
fi

begin_case "a quick drain clears on the first retry well under five seconds" drain-fast-initial
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
drain_statuses "$(not_ready 1 execution_launch)" "$READY" "$LIFTED"
run_built_installer
assert_rc 0
assert_steps 'go build' 'drain request' 'drain status' 'drain status' 'defaults read' \
    'defaults delete' pgrep snapshot 'defaults delete' "open $destination" 'drain status'
assert_sleep_args 0.5

begin_case "a slow drain polls every 0.5s for five seconds then backs off to five seconds" drain-backoff
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
not_ready_one=$(not_ready 1 execution_launch)
drain_statuses \
    "$not_ready_one" "$not_ready_one" "$not_ready_one" "$not_ready_one" "$not_ready_one" \
    "$not_ready_one" "$not_ready_one" "$not_ready_one" "$not_ready_one" "$not_ready_one" \
    "$not_ready_one" "$not_ready_one" "$READY" "$LIFTED"
run_built_installer
assert_rc 0
assert_sleep_args 0.5 0.5 0.5 0.5 0.5 0.5 0.5 0.5 0.5 0.5 5 5

# The 2026-12-15 cutover waited over an hour on one launch the installed
# daemon could never release, and the installer only repeated its count.
# The blocker's identity prints at once, the stuck warning and the way out
# print once when the same blocker has held for ten minutes, and the wait
# goes on until ready.
begin_case "a drain stuck on the same blocker names it and warns once" drain-stuck
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
DETAILS="execution_launch=invocation:inv-a"
stuck=$(with_details 1 execution_launch)
drain_statuses "$stuck" "$stuck" "$stuck" "$stuck" "$READY" "$LIFTED"
clock 1000 1599 1600 1700
run_built_installer
assert_rc 0
assert_contains "waiting for the daemon to drain: 1 execution_launch"
assert_contains "  execution_launch invocation:inv-a"
if [[ "$(grep -c 'the drain looks stuck' <<<"$OUT")" -eq 1 ]]; then
    pass=$((pass + 1))
else
    report_failure "the stuck warning must print exactly once"
fi
before_warning=${OUT%%the drain looks stuck*}
if [[ "$before_warning" != "$OUT" && "$before_warning" == *"execution_launch invocation:inv-a"* ]]; then
    pass=$((pass + 1))
else
    report_failure "the blocker must print before the stuck warning"
fi
assert_contains "everything it waits on has blocked for 600 seconds"
assert_contains "interrupt it (Ctrl-C), which"
assert_contains "stop it from the Freeside menu and run"
assert_contains "drain and takes no update checkpoint"
assert_steps 'go build' 'drain request' 'drain status' 'drain status' 'drain status' \
    'drain status' 'drain status' 'defaults read' 'defaults delete' pgrep snapshot \
    'defaults delete' "open $destination" 'drain status'
assert_contains "the daemon is drained and ready to restart"

# A blocker replaced at the same count is progress: the new identity prints
# and the stuck interval starts again, so no warning follows.
begin_case "a blocker replaced at the same count restarts the stuck interval" drain-replaced
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
DETAILS="execution_launch=invocation:inv-a"
first=$(with_details 1 execution_launch)
DETAILS="execution_launch=invocation:inv-b"
replaced=$(with_details 1 execution_launch)
drain_statuses "$first" "$first" "$replaced" "$replaced" "$READY" "$LIFTED"
clock 0 599 600 1199
run_built_installer
assert_rc 0
assert_contains "  execution_launch invocation:inv-a"
assert_contains "  execution_launch invocation:inv-b"
assert_omits "the drain looks stuck"
assert_contains "the daemon is drained and ready to restart"

# Order and the as_of timestamp are not changes: the same two blockers in
# a new order still warn once the interval passes, and print only once.
begin_case "reordered blockers with a new timestamp still count as stuck" drain-reordered
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
DETAILS="execution_launch=invocation:inv-a probe=model-discovery:3"
ordered=$(with_details 1 execution_launch 1 probe)
DETAILS="probe=model-discovery:3 execution_launch=invocation:inv-a"
reordered=$(with_details 1 probe 1 execution_launch)
reordered=${reordered/'"as_of":"2026-11-12T00:00:00Z"'/'"as_of":"2026-11-12T00:09:00Z"'}
drain_statuses "$ordered" "$reordered" "$ordered" "$READY" "$LIFTED"
clock 0 300 600
run_built_installer
assert_rc 0
if [[ "$(grep -c 'waiting for the daemon to drain' <<<"$OUT")" -eq 1 ]]; then
    pass=$((pass + 1))
else
    report_failure "reordered blockers must not print again"
fi
if [[ "$(grep -c 'the drain looks stuck' <<<"$OUT")" -eq 1 ]]; then
    pass=$((pass + 1))
else
    report_failure "reordered blockers must still warn once"
fi
assert_contains "    probe model-discovery:3"

# A publication pass that comes and goes beside a held review launch ends
# and begins between polls. Its coming and going prints, but it does not
# restart the interval of the launch that never moves, which warns once.
begin_case "a pass that comes and goes does not hide a stuck blocker" drain-stuck-flicker
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
DETAILS="review_launch=invocation:inv-r"
held=$(with_details 1 review_launch)
DETAILS="review_launch=invocation:inv-r publication=publication-pass:1"
passing=$(with_details 1 review_launch 1 publication)
drain_statuses "$held" "$passing" "$held" "$passing" "$held" "$READY" "$LIFTED"
clock 0 300 600 900 1200
run_built_installer
assert_rc 0
assert_contains "  publication publication-pass:1"
if [[ "$(grep -c 'the drain looks stuck' <<<"$OUT")" -eq 1 ]]; then
    pass=$((pass + 1))
else
    report_failure "a blocker beside a pass that comes and goes must warn exactly once"
fi
assert_contains "    review_launch invocation:inv-r"
assert_contains "the daemon is drained and ready to restart"

# An older daemon reports counts only. Its unchanged counts still warn, and
# the warning says the identities are unavailable.
begin_case "a daemon with counts only still warns and says why it names nothing" drain-stuck-counts
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
drain_statuses "$(not_ready 1 execution_launch)" "$(not_ready 1 execution_launch)" "$READY" "$LIFTED"
clock 0 600
run_built_installer
assert_rc 0
assert_contains "the drain looks stuck"
assert_contains "the identities of the blocking"
assert_contains "    1 execution_launch"
assert_contains "the daemon is drained and ready to restart"

# The warning gives the operator a way out but takes none itself: an
# interrupt after it cancels the drain and replaces nothing.
begin_case "an interrupt after the stuck warning cancels the drain" drain-stuck-interrupted
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
export STUB_TERM_ON_SLEEP_NUMBER=3
DETAILS="execution_launch=invocation:inv-a"
drain_statuses "$(with_details 1 execution_launch)"
clock 0 600 700
run_built_installer
assert_rc 130
assert_contains "the drain looks stuck"
assert_contains "canceled the drain; the installed daemon keeps serving"
assert_steps 'go build' 'drain request' 'drain status' 'drain status' 'drain status' 'drain cancel'
assert_absent "$CASE_DIR/defaults-calls"
assert_absent "$(dirname "$prod_db")/update-checkpoint"
assert_inode "$destination" "$old_inode" "an interrupted stuck drain replaced the installed app"

begin_case "a drain that keeps cordoned launches running says how many" drain-keeps-cordoned
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
reviewing=$(not_ready 1 review_launch)
drain_statuses "${reviewing%\}},\"cordoned_launches_kept\":2}" \
    "${READY%\}},\"cordoned_launches_kept\":0}" "$LIFTED"
run_built_installer
assert_rc 0
assert_file_contains "$CASE_DIR/drain-calls" "-status -update-target"
assert_contains "2 cordoned launches keep running across the update"
assert_omits "0 cordoned launches keep running"
assert_contains "the daemon is drained and ready to restart"
}

absent_daemon_cases() {
# freesided drain refuses when no daemon holds the database; there is then
# nothing to drain, and the install goes on, starts the new daemon, and waits
# for it to serve (#3707).
begin_case "with no daemon running, a changed install skips the drain wait" drain-absent
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
run_built_installer
assert_rc 0
assert_contains "no prod daemon is running, so there is nothing to drain"
assert_contains "the new freesided is serving"
assert_steps 'go build' 'drain request' pgrep 'defaults read' 'defaults delete' \
    'new app daemon start' 'drain status'

# On the no-daemon path, a new daemon that exits at every start must fail the
# install with the error it logged during this run, not a stale line from an
# earlier run (#3707).
begin_case "with no daemon running, a new daemon that exits at start fails with its log error" \
    drain-absent-start-fails
destination=$CASE_DIR/Applications/Freeside.app
daemon_dir="$CASE_DIR/home/Library/Application Support/Freeside/daemon"
log_path="$daemon_dir/freesided.log"
mkdir -p "$daemon_dir"
printf 'freesided: stale error from an earlier run\n' >"$log_path"
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_NEW_DAEMON_EXITS=true
export FREESIDE_MAC_REOPEN_TIMEOUT=1
run_built_installer --launch
assert_rc 1
assert_contains "the new freesided did not serve within 1 seconds"
assert_contains "freesided: listen tcp 100.64.0.1:7331: bind: address already in use"
assert_omits "stale error from an earlier run"
assert_steps 'go build' 'drain request' pgrep 'defaults read' 'defaults delete' \
    'new app daemon start' 'drain status' 'drain status' 'drain status'
assert_sleep_args 0.5 0.5

begin_case "wait_for_reopen catches a quick start on the first retry" reopen-fast-initial
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_REOPEN_AFTER_POLLS=1
run_built_installer
assert_rc 0
assert_contains "the new freesided is serving"
assert_sleep_args 0.5

begin_case "wait_for_reopen backs off after five seconds and clamps the final sleep to the timeout" \
    reopen-backoff-clamped
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_NEW_DAEMON_EXITS=true
export FREESIDE_MAC_REOPEN_TIMEOUT=7
run_built_installer
assert_rc 1
assert_contains "the new freesided did not serve within 7 seconds"
assert_sleep_args 0.5 0.5 0.5 0.5 0.5 0.5 0.5 0.5 0.5 0.5 2

# A daemon start that hits the command's own deadline (exit 4, e.g. waiting out
# Tailscale) continues to the serve wait, and --launch opens only once it serves.
begin_case "with no daemon running, daemon start deadline still waits to serve before --launch" \
    drain-absent-start-deadline
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_APP_START_RC=4
run_built_installer --launch
assert_rc 0
assert_contains "the new freesided is serving"
assert_steps 'go build' 'drain request' pgrep 'defaults read' 'defaults delete' \
    'new app daemon start' 'drain status' "open $destination"

# Any other non-zero exit from daemon start fails immediately.
begin_case "with no daemon running, an unexpected daemon start error stops the install" \
    drain-absent-start-error
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_APP_START_RC=1
run_built_installer
assert_rc 1
assert_contains "FreesideMac daemon start exited 1"
assert_steps 'go build' 'drain request' pgrep 'defaults read' 'defaults delete' \
    'new app daemon start'

# A running daemon that cannot drain (older than the drain command, or any
# other failure) stops the install before the quit, with the installed app
# and the marker untouched. The request may have landed, so it is canceled.
# The installer tells "no daemon" from a failed drain by freesided's own
# refusal text, which the stub above copies; pin it to the source so a
# rewording fails here rather than stopping every install with no daemon.
begin_case "the no-daemon match is freesided drain's refusal text" drain-refusal-text
# shellcheck disable=SC2016 # both patterns are literal source text
if grep -Fq '"drain: no daemon is running on %s; there is nothing to drain"' \
    "$SCRIPT_DIR/../daemon/cmd/freesided/drain.go" &&
    grep -Fq 'grep -Fq "no daemon is running" "$drain_error"' "$TRANSACTION"; then
    pass=$((pass + 1))
else
    report_failure "freesided drain's no-daemon refusal no longer matches the installer"
fi

begin_case "a running daemon that cannot drain stops the install unchanged" drain-unsupported
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=unsupported
export STUB_MARKER_SET=true
run_built_installer
assert_rc 1
assert_contains "the running daemon could not drain, so nothing was replaced"
assert_steps 'go build' 'drain request' 'drain cancel'
assert_absent "$CASE_DIR/defaults-calls"
assert_inode "$destination" "$old_inode" "a failed drain replaced the installed app"
assert_absent "$destination.install-staging"

begin_case "a daemon still checking stops the next install and is left running" drain-starting
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=starting
export STUB_MARKER_SET=true
run_built_installer
assert_rc 1
assert_contains "leave it running, then re-run the installer."
assert_omits "Stop the"
assert_steps 'go build' 'drain request'
assert_absent "$CASE_DIR/defaults-calls"
assert_inode "$destination" "$old_inode" "a daemon still checking had its app replaced"

begin_case "a daemon that answers while checking stops the next install and is left running" drain-checking
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=checking
export STUB_MARKER_SET=true
run_built_installer
assert_rc 1
assert_contains "leave it running, then re-run the installer."
assert_omits "Stop the"
assert_steps 'go build' 'drain request'
assert_absent "$CASE_DIR/defaults-calls"
assert_inode "$destination" "$old_inode" "a daemon still checking had its app replaced"

begin_case "the unanswered-daemon match is freesided's refusal text" drain-starting-text
if grep -Fq 'has published no control address yet' "$SCRIPT_DIR/../daemon/cmd/freesided/store_access.go" &&
    grep -Fq 'has published no control address yet' "$TRANSACTION"; then
    pass=$((pass + 1))
else
    report_failure "freesided's unanswered-daemon refusal no longer matches the installer"
fi

begin_case "the checking-daemon match is freesided's refusal text" drain-checking-text
if grep -Fq 'is still running its start-up checks' "$SCRIPT_DIR/../daemon/internal/daemoncompose/start_checks.go" &&
    grep -Fq 'is still running its start-up checks' "$TRANSACTION"; then
    pass=$((pass + 1))
else
    report_failure "freesided's start-check refusal no longer matches the installer"
fi

begin_case "--force sends a forced drain and swaps once ready" drain-force
destination=$CASE_DIR/Applications/Freeside.app
prod_db="$CASE_DIR/home/Library/Application Support/Freeside/daemon/freeside.db"
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
drain_statuses "$(not_ready 1 execution_launch)" "$READY" "$LIFTED"
run_built_installer --force
assert_rc 0
assert_contains "requested a forced drain"
assert_first_drain_call "drain -db $prod_db -force"
assert_steps 'go build' 'drain force' 'drain status' 'drain status' 'defaults read' \
    'defaults delete' pgrep snapshot 'defaults delete' "open $destination" 'drain status'

# An install killed after a drained swap leaves the new bundle in place, the
# marker deleted, and the old daemon drained. A re-run of the same sources
# must not read that as unchanged: it drains again (already drained, so
# ready at once) and opens the app, whose new daemon lifts the drain.
begin_case "an unchanged bundle with the marker absent drains and opens the app" \
    daemon-unchanged-marker-absent
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
install_first_generation
export STUB_DRAIN=running
drain_statuses "$READY" "$LIFTED"
run_built_installer
assert_rc 0
assert_contains "freesided changed; the daemon restarts on the new build"
assert_contains "the daemon is drained and ready to restart"
assert_steps 'go build' 'defaults read' 'drain request' 'drain status' 'defaults read' \
    'defaults delete' pgrep snapshot 'defaults delete' "open $destination" 'drain status'

# Each way out between the drain request and a verified new bundle cancels
# the drain and puts back a marker it deleted, so the old install keeps
# serving with no restart at the next app launch.
begin_case "an interrupt during the drain wait cancels the drain" drain-interrupted
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
export STUB_TERM_ON_SLEEP=true
drain_statuses "$(not_ready 1 review_launch)"
run_built_installer
assert_rc 130
assert_contains "canceled the drain; the installed daemon keeps serving"
assert_steps 'go build' 'drain request' 'drain status' 'drain cancel'
assert_absent "$CASE_DIR/defaults-calls"
assert_inode "$destination" "$old_inode" "an interrupted drain replaced the installed app"

# A second interrupt kills the first cancel. The drain must not then be left
# in force with nothing said: bash 5 re-enters the handler, which cancels
# again; bash 3.2 does not, and the undo reports that the cancel failed.
begin_case "a second interrupt during the cancel never leaves the drain silently" \
    drain-interrupted-twice
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_TERM_ON_SLEEP=true
export STUB_TERM_ON_CANCEL=true
drain_statuses "$(not_ready 1 review_launch)"
run_built_installer
assert_rc 130
if [[ "$OUT" == *"canceled the drain; the installed daemon keeps serving"* ||
    "$OUT" == *"could not cancel the drain request"* ]]; then
    pass=$((pass + 1))
else
    report_failure "an interrupted cancel left the drain with no message:"$'\n'"$OUT"
fi

begin_case "a failed quit after the drain cancels it and restores the marker" drain-quit-fails
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
export STUB_APP_RUNNING=true
drain_statuses "$READY"
run_built_installer
assert_rc 1
assert_contains "the installed app is still running; quit it and re-run"
if [[ "$(tail -2 "$CASE_DIR/install-steps")" == "$(printf '%s\n' 'drain cancel' 'defaults write')" ]]; then
    pass=$((pass + 1))
else
    report_failure "install steps end: $(tail -2 "$CASE_DIR/install-steps"), want the cancel and the marker restore"
fi
assert_file_contains "$CASE_DIR/defaults-calls" \
    "after-build write ai.freeside.app.macos FreesideLaunchAgentRegistrationCurrent -bool true"
assert_inode "$destination" "$old_inode" "a failed quit replaced the installed app"

begin_case "a swap rollback after the drain cancels it and restores the marker" drain-rollback
destination=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$destination"
old_inode=$(inode "$destination")
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_MARKER_SET=true
export STUB_FAIL_VERIFY_CALL=4
drain_statuses "$READY"
run_built_installer
assert_rc 1
assert_contains "restored the previous install"
assert_steps 'go build' 'drain request' 'drain status' 'defaults read' 'defaults delete' \
    pgrep snapshot 'defaults delete' 'drain cancel' 'defaults write'
# The rolled-back swap never opened the new app, so the database was never
# at risk and the checkpoint goes with the rollback.
assert_absent "$CASE_DIR/home/Library/Application Support/Freeside/daemon/update-checkpoint"
# The undo runs before the restore, so a failed restore cannot skip it.
after_cancel=${OUT#*canceled the drain}
if [[ "$after_cancel" != "$OUT" && "$after_cancel" == *"restored the previous install"* ]]; then
    pass=$((pass + 1))
else
    report_failure "the rollback must cancel the drain before it restores the bundle"
fi
assert_inode "$destination" "$old_inode" "a rolled-back swap did not restore the installed app"
}

update_undo_cases() {
# The old daemon stays drained and no new build ever lifts the drain: after
# the bound (10 seconds, three polls), the installer stops the daemon
# through the new app, puts the checkpoint back (retrying once while the
# lock is still held), puts the old app back, starts its daemon, and lifts
# the drain, then exits nonzero naming why.
begin_update_case "a new daemon that never lifts the drain is undone" undo-timeout
export STUB_UNDO_LOCKED=1
drain_statuses "$READY"
run_built_installer
assert_rc 1
assert_steps 'go build' 'drain request' 'drain status' 'defaults read' 'defaults delete' \
    pgrep snapshot 'defaults delete' "open $destination" 'drain status' 'drain status' \
    'drain status' 'drain status' 'drain status' 'drain status' 'drain status' 'drain status' \
    'drain status' 'drain status' 'drain status' 'drain status' pgrep 'new app daemon stop' \
    undo-update undo-update 'old app daemon start' 'drain cancel'
assert_sleep_args 0.5 0.5 0.5 0.5 0.5 0.5 0.5 0.5 0.5 0.5 5 5
assert_contains "undid the update: the new freesided did not start and lift the drain within 10 seconds"
assert_file_contains "$CASE_DIR/undo-calls" \
    "undo-update -db $prod_db -checkpoint $checkpoint_dir/freeside.db -sha256 $checkpoint_sha"
assert_app_is old
assert_absent "$destination.install-superseded"
assert_absent "$destination.install-rejected"
assert_absent "$checkpoint_dir"

# The new build lifted the drain and then failed: its database may hold
# work it launched, so nothing is restored and the new daemon starts again.
begin_update_case "a new daemon that lifted the drain and then failed is started again" undo-lifted
export STUB_UNDO_RC=3
drain_statuses "$READY"
run_built_installer
assert_rc 1
assert_contains "the new build had already lifted the update drain"
assert_contains "The new daemon was started again"
if [[ "$(tail -3 "$CASE_DIR/install-steps")" == "$(printf '%s\n' 'new app daemon stop' undo-update 'new app daemon start')" ]]; then
    pass=$((pass + 1))
else
    report_failure "install steps end: $(tail -3 "$CASE_DIR/install-steps"), want the stop, the refused undo, and the new start"
fi
assert_app_is new
assert_absent "$destination.install-superseded"
assert_absent "$checkpoint_dir"

# Under v2 checkpoints (#5017), logs and PIDs never authorize or skip undo:
# if the new daemon has not established readiness by the limit, locked
# undo-update decides. Pre-lift (exit 0) restores the old build; post-lift
# (exit 3) keeps the new build and restarts it.
begin_update_case "under v2 a lifted log and steady PID still defer to locked undo-update (post-lift kept)" checking-steady
export STUB_LIFTS_ON_OPEN=true
export STUB_UNDO_RC=3
drain_statuses "$READY" unanswered
daemon_pids_seen 4101
run_built_installer
assert_lifted_update_failed
assert_contains "The new daemon was started again."

begin_update_case "under v2 a lifted log and steady PID undo cleanly when the DB never lifted" \
    checking-log-cannot-skip-undo
export STUB_LIFTS_ON_OPEN=true
drain_statuses "$READY" unanswered
daemon_pids_seen 4101
run_built_installer
assert_update_undone "$limit_reached"

begin_update_case "a new daemon that lifts the drain and exits fails the install" checking-exited
export STUB_LIFTS_ON_OPEN=true
export STUB_UNDO_RC=3
export STUB_APP_START_RC=4
drain_statuses "$READY" unanswered
daemon_pids_seen ""
run_built_installer
assert_lifted_update_failed
assert_contains "The new daemon did not start; start it from the Freeside menu."

begin_update_case "a new daemon that lifts the drain and keeps crashing fails the install" \
    checking-crash-loop
export STUB_LIFTS_ON_OPEN=true
export STUB_UNDO_RC=3
export STUB_APP_START_RC=4
drain_statuses "$READY" unanswered
daemon_pids_seen 4101 4102 4103
run_built_installer
assert_lifted_update_failed
assert_contains "The new daemon is running but hasn't answered yet; leave it running."
assert_omits "start it from the Freeside menu"

begin_update_case "a steady new daemon that never lifts the drain is undone" checking-not-lifted
drain_statuses "$READY" unanswered
daemon_pids_seen 4101
run_built_installer
assert_update_undone "$limit_reached"

begin_update_case "a lift logged before this update doesn't count" checking-stale-lift
mkdir -p "$state_dir"
printf 'time=2026-12-01T00:00:00.000Z level=INFO msg="lifted the update drain a previous build requested" build=sha256:21\n' \
    >"$state_dir/freesided.log"
drain_statuses "$READY" unanswered
daemon_pids_seen 4101
run_built_installer
assert_update_undone "$limit_reached"

begin_update_case "a refused undo of a running daemon never says to start it" checking-undo-refused
export STUB_UNDO_RC=1
drain_statuses "$READY" unanswered
daemon_pids_seen 4101
run_built_installer
assert_rc 1
assert_contains "The daemon is still running. Re-run the installer to retry the undo."
assert_omits "daemon start"
assert_exists "$checkpoint_dir/freeside.db"
assert_exists "$destination.install-superseded"

begin_update_case "an undo whose old daemon is slow to answer never says to start it" \
    checking-old-daemon-slow
export STUB_APP_START_RC=4
drain_statuses "$READY" unanswered
daemon_pids_seen 4101
run_built_installer
assert_rc 1
assert_contains "is running but hasn't answered yet. Wait until it answers, then re-run the installer
  to lift the drain."
assert_omits "from the Freeside menu"
assert_app_is old
assert_exists "$checkpoint_dir/swapped"
}

interrupted_updates_cases() {
begin_interrupted_legacy_update "a re-run preserves legacy v1 still-checking resume" \
    checking-resume-legacy-v1
run_built_installer
assert_legacy_update_left_checking

begin_interrupted_legacy_update "fast initial samples alone never establish 60s stability" \
    checking-fast-samples-not-steady
export STUB_APP_START_RC=4
daemon_pids_at "0 4101" "15 "
run_built_installer
assert_lifted_update_failed
assert_contains "checking for up to 120s more that it keeps running"

begin_interrupted_legacy_update "a daemon replaced more than once fails even when the last one stays" \
    checking-crash-loop-legacy
daemon_pids_at "0 4101" "5 4102" "10 4103"
run_built_installer
assert_lifted_update_failed

begin_interrupted_legacy_update "a daemon steady for less than 60s at the 120s extension boundary fails" \
    checking-extension-boundary-59
daemon_pids_at "0 4101" "45 " "61 4102"
run_built_installer
assert_lifted_update_failed
assert_extension_ran_to_its_limit

begin_interrupted_legacy_update "a daemon steady for 60s at the 120s extension boundary succeeds" \
    checking-extension-boundary-60
daemon_pids_at "0 4101" "45 " "60 4102"
run_built_installer
assert_legacy_update_left_checking
assert_extension_ran_to_its_limit

begin_interrupted_legacy_update "a PID gap resets stability so the same PID must hold for 60 continuous seconds" \
    checking-pid-gap-resets
export STUB_APP_START_RC=4
daemon_pids_at "0 4101" "50 " "55 4101" "100 "
run_built_installer
assert_lifted_update_failed

begin_interrupted_legacy_update "a PID that recovers after a gap and holds for 60 continuous seconds succeeds" \
    checking-pid-gap-recovers
daemon_pids_at "0 4101" "50 " "55 4101"
run_built_installer
assert_legacy_update_left_checking

begin_interrupted_lifted_update "a re-run of a v2 interrupted update consults locked undo-update" \
    checking-resume-v2-lifted
export STUB_UNDO_RC=3
run_built_installer
assert_lifted_update_failed
assert_file_omits "$CASE_DIR/install-steps" "go build"

begin_interrupted_lifted_update "a re-run with corrupt v2 checkpoint metadata fails closed" \
    checking-resume-corrupt-v2
grep -v '^REQUIRE_EXECUTION=' "$checkpoint_dir/update.env" >"$CASE_DIR/corrupt-update.env"
cp "$CASE_DIR/corrupt-update.env" "$checkpoint_dir/update.env"
run_built_installer
assert_rc 1
assert_contains "invalid REQUIRE_EXECUTION"
assert_exists "$checkpoint_dir/update.env"
assert_exists "$destination.install-superseded"
assert_absent "$CASE_DIR/undo-calls"

begin_interrupted_lifted_update "a re-run with a legacy checkpoint missing LOG_SIZE undoes the update" \
    checking-resume-no-log-size
grep -Ev '^(CHECKPOINT_VERSION|NEW_DAEMON_BUILD|REQUIRE_EXECUTION|DATABASE_PATH|LOG_SIZE)=' "$checkpoint_dir/update.env" >"$CASE_DIR/older-update.env"
cp "$CASE_DIR/older-update.env" "$checkpoint_dir/update.env"
run_built_installer
assert_update_undone "$stopped_earlier"

begin_interrupted_lifted_update "a re-run with a truncated daemon log undoes the update" \
    checking-resume-truncated-log
: >"$state_dir/freesided.log"
run_built_installer
assert_update_undone "$stopped_earlier"

begin_interrupted_lifted_update "a re-run with no daemon log undoes the update" \
    checking-resume-no-log
rm "$state_dir/freesided.log"
run_built_installer
assert_update_undone "$stopped_earlier"

begin_interrupted_lifted_update "a re-run with an unreadable daemon log undoes the update" \
    checking-resume-unreadable-log
rm "$state_dir/freesided.log"
mkdir "$state_dir/freesided.log"
run_built_installer
assert_update_undone "$stopped_earlier"

begin_case "the lifted-drain match is freesided's log text" drain-lift-text
if grep -Fq 'logger.Info("lifted the update drain a previous build requested"' \
    "$SCRIPT_DIR/../daemon/internal/daemoncompose/update_drain.go" &&
    grep -Fq 'msg="lifted the update drain a previous build requested"' "$TRANSACTION"; then
    pass=$((pass + 1))
else
    report_failure "freesided's lifted-drain log text no longer matches the installer"
fi
}

undo_resumes_cases() {
# Any other refusal keeps everything a re-run needs: the owner-only
# checkpoint, the new freesided, and the previous app.
begin_update_case "a refused undo keeps the checkpoint and the previous app" undo-refused
export STUB_UNDO_RC=1
drain_statuses "$READY"
run_built_installer
assert_rc 1
assert_contains "the database could not be put back (freesided
  undo-update exited 1)"
assert_app_is new
assert_exists "$destination.install-superseded"
assert_exists "$checkpoint_dir/swapped"
assert_exists "$checkpoint_dir/freesided"
assert_file_contains "$checkpoint_dir/update.env" "CHECKPOINT_SHA256=$checkpoint_sha"
assert_mode "$checkpoint_dir" 700
assert_mode "$checkpoint_dir/freeside.db" 600

# An interrupt during the watch leaves the update pending. The re-run
# resolves it before building anything: the new daemon never reopened, so
# it undoes the update and stops rather than install the same build again.
begin_update_case "an interrupted watch is undone by the next run" undo-resume
export STUB_TERM_ON_SLEEP=true
drain_statuses "$READY"
run_built_installer
assert_rc 130
assert_contains "re-run the installer to finish checking this update"
assert_exists "$checkpoint_dir/swapped"
assert_exists "$destination.install-superseded"
unset STUB_TERM_ON_SLEEP
reset_case_records
run_built_installer
assert_rc 1
assert_steps 'drain status' pgrep 'new app daemon stop' undo-update 'old app daemon start' \
    'drain cancel'
assert_absent "$CASE_DIR/sleep-args"
assert_contains "undid the update: a previous install stopped before the new freesided reopened"
assert_app_is old
assert_absent "$checkpoint_dir"

# A run stopped after the database swap never repeats it: the checkpoint is
# gone, so the re-run skips the stop and the undo and finishes the rest.
begin_update_case "a re-run after the database was restored never restores it again" \
    undo-resume-restored
export STUB_APP_START_RC=4
drain_statuses "$READY"
run_built_installer
assert_rc 1
assert_contains "The database and the previous app are back, but its daemon
  did not start"
assert_app_is old
assert_absent "$checkpoint_dir/freeside.db"
unset STUB_APP_START_RC
reset_case_records
run_built_installer
assert_rc 1
assert_steps pgrep 'old app daemon start' 'drain cancel'
assert_contains "undid the update: a previous install stopped before the new freesided reopened"
assert_absent "$checkpoint_dir"

# Rebuilt sources can match the installed app's digest, so the previous app is
# known by its inode once it's back in place.
begin_update_case "a re-run knows a restored app whose daemon has the new one's sources" \
    undo-resume-same-sources
printf 'FreesideDaemonDigest=%s\n' "$(sha256_of "$CASE_DIR/freesided")" >>"$destination/Contents/Info.plist"
export STUB_APP_START_RC=4
drain_statuses "$READY"
run_built_installer
assert_rc 1
assert_app_is old
assert_absent "$destination.install-superseded"
assert_exists "$checkpoint_dir/swapped"
unset STUB_APP_START_RC
reset_case_records
run_built_installer
assert_contains "undid the update: a previous install stopped before the new freesided reopened"
assert_app_is old
assert_absent "$checkpoint_dir"

# A set-aside database means an undo started, so a daemon answering with no
# drain may run on an empty database it created mid-swap: the re-run
# finishes the undo instead of keeping that daemon and deleting the
# checkpoint.
begin_update_case "a re-run with a set-aside database never reads it as reopened" \
    undo-resume-set-aside
export STUB_TERM_ON_SLEEP=true
drain_statuses "$READY"
run_built_installer
assert_rc 130
unset STUB_TERM_ON_SLEEP
reset_case_records
printf 'real data\n' >"$prod_db.update-failed"
drain_statuses "$LIFTED"
rm -f "$CASE_DIR/drain-status-count"
run_built_installer
assert_rc 1
assert_steps pgrep 'new app daemon stop' undo-update 'old app daemon start' 'drain cancel'
assert_contains "undid the update: a previous install stopped before the new freesided reopened"
assert_app_is old

# A re-run whose new daemon did reopen keeps it, and installs as usual.
begin_update_case "a re-run whose new daemon reopened cleans up and installs" undo-resume-reopened
export STUB_TERM_ON_SLEEP=true
drain_statuses "$READY"
run_built_installer
assert_rc 130
unset STUB_TERM_ON_SLEEP
reset_case_records
drain_statuses "$LIFTED" "$READY" "$LIFTED"
rm -f "$CASE_DIR/drain-status-count"
run_built_installer
assert_rc 0
assert_contains "the previous update's new freesided reopened; removed its checkpoint and the previous app"
assert_contains "the new freesided started and lifted the drain"
assert_absent "$checkpoint_dir"
assert_absent "$destination.install-superseded"
}

executing_daemon_cases() {
# Installer success for a daemon that executed (#3999). The old daemon's
# status is read before the drain request, the new one's once it has lifted
# the drain, both with the tier's database.

begin_update_case "an update of an executing daemon whose new daemon executes succeeds" execution-kept
export STUB_EXECUTION=running
execution_statuses "$EXECUTES" "$EXECUTES"
drain_statuses "$READY" "$LIFTED"
run_built_installer
assert_rc 0
assert_contains "the running daemon executes; the new one must execute too"
assert_contains "the new freesided started and lifted the drain; removed the checkpoint"
assert_steps 'go build' 'execution status' 'drain request' 'drain status' 'defaults read' \
    'defaults delete' pgrep snapshot 'defaults delete' "open $destination" 'drain status' \
    'execution status'
if [[ "$(cat "$CASE_DIR/execution-calls" 2>/dev/null)" == "$(printf 'execution status -db %s\n' "$prod_db" "$prod_db")" ]]; then
    pass=$((pass + 1))
else
    report_failure "execution calls: $(cat "$CASE_DIR/execution-calls" 2>/dev/null), want two status reads of $prod_db"
fi
assert_app_is new
assert_absent "$checkpoint_dir"
assert_absent "$destination.install-superseded"

# Under v2, serving without executing when execution was required routes
# through locked undo-update: pre-lift restores the old build; post-lift
# (exit 3) keeps the new build and gives actionable recovery instructions.
begin_update_case "an executing daemon replaced by one that doesn't execute before lift is undone" execution-lost-prelift
export STUB_EXECUTION=running
execution_statuses "$EXECUTES" "$SERVES_ONLY"
drain_statuses "$READY" "$LIFTED"
run_built_installer
assert_update_undone "the new freesided serves without executing, and the daemon it replaced executed"

begin_update_case "an executing daemon replaced by one that lifted without executing keeps the new build" execution-lost
export STUB_EXECUTION=running
export STUB_UNDO_RC=3
execution_statuses "$EXECUTES" "$SERVES_ONLY"
drain_statuses "$READY" "$LIFTED"
run_built_installer
assert_lifted_update_failed
assert_contains "serves without executing, and the daemon it replaced executed"
assert_contains "execution status -db \"$prod_db\""

begin_update_case "an update waits for the new daemon's start-up checks to pass" checks-pass
export STUB_EXECUTION=running
export FREESIDE_MAC_REOPEN_TIMEOUT=20
execution_statuses "$EXECUTES" "$CHECKING" "$CHECKING" "$EXECUTES"
drain_statuses "$READY" "$LIFTED"
run_built_installer
assert_rc 0
assert_contains "the new freesided started and lifted the drain; removed the checkpoint"
assert_app_is new
assert_absent "$checkpoint_dir"

begin_update_case "unreadable execution status cannot establish success for an executing update" checks-unreadable
export STUB_EXECUTION=running
execution_statuses "$EXECUTES" "not-json"
drain_statuses "$READY" "$LIFTED"
run_built_installer
assert_update_undone "$limit_reached"

begin_update_case "pending checks at the limit undo pre-lift and keep post-lift" \
    checks-outlast-limit
export STUB_EXECUTION=running
export STUB_UNDO_RC=3
execution_statuses "$EXECUTES" "$CHECKING"
drain_statuses "$READY" "$LIFTED"
daemon_pids_seen 4101
run_built_installer
assert_lifted_update_failed

begin_update_case "a new daemon that answers but keeps crashing in its checks fails the install" \
    checks-crash-loop
export STUB_EXECUTION=running
export STUB_UNDO_RC=3
execution_statuses "$EXECUTES" "$CHECKING"
drain_statuses "$READY" "$LIFTED"
daemon_pids_seen 4101 4102 4103
run_built_installer
assert_lifted_update_failed

begin_update_case "an interrupted executing update remembers REQUIRE_EXECUTION on resume" \
    checks-resume
export STUB_EXECUTION=running
export STUB_TERM_ON_SLEEP=true
execution_statuses "$EXECUTES" "$CHECKING"
drain_statuses "$READY" "$LIFTED"
daemon_pids_seen 4101
run_built_installer
assert_rc 130
assert_exists "$checkpoint_dir/freeside.db"
assert_file_contains "$checkpoint_dir/update.env" "REQUIRE_EXECUTION=true"
unset STUB_TERM_ON_SLEEP
reset_case_records
execution_statuses "$SERVES_ONLY"
drain_statuses "$LIFTED"
run_built_installer
assert_update_undone "the previous update's new freesided serves without executing, and the daemon it replaced executed"
assert_file_omits "$CASE_DIR/install-steps" "go build"

begin_update_case "an update whose new daemon fails its start-up checks after lift keeps the new build" checks-fail
export STUB_EXECUTION=running
export STUB_UNDO_RC=3
export FREESIDE_MAC_REOPEN_TIMEOUT=20
execution_statuses "$EXECUTES" "$CHECKING" "$CHECKING" "$SERVES_ONLY"
drain_statuses "$READY" "$LIFTED"
run_built_installer
assert_lifted_update_failed
assert_contains "serves without executing, and the daemon it replaced executed"

# An old daemon that gave no execution status (a tier other than prod, or a
# build without the route) is not compared: the update succeeds as before.
begin_update_case "an old daemon with no execution status skips the check" execution-unknown
drain_statuses "$READY" "$LIFTED"
run_built_installer
assert_rc 0
assert_omits "the running daemon executes"
if [[ "$(wc -l <"$CASE_DIR/execution-calls" 2>/dev/null | tr -d '[:space:]')" == 2 ]]; then
    pass=$((pass + 1))
else
    report_failure "execution calls: $(cat "$CASE_DIR/execution-calls" 2>/dev/null), want the old daemon's read and one wait for the checks"
fi
assert_app_is new
assert_absent "$checkpoint_dir"

for force in "" --force; do
    begin_update_case "an executing daemon whose new reviewer is unapproved keeps running${force:+ ($force)}" \
        "review-unapproved${force}"
    mkdir -p "$state_dir"
    printf 'live database\n' >"$prod_db"
    old_inode=$(inode "$destination")
    export STUB_EXECUTION=running
    export STUB_REVIEW_APPROVAL=refused
    execution_statuses "$EXECUTES"
    drain_statuses "$READY" "$LIFTED"
    run_built_installer ${force:+"$force"}
    unset STUB_REVIEW_APPROVAL
    assert_rc 1
    assert_contains "reviewer configuration is not approved by every active trust profile"
    assert_contains "the new freesided failed its database check; the installed app and daemon are unchanged"
    assert_steps 'go build' 'execution status' 'check-database review'
    assert_file_contains "$CASE_DIR/check-database-args" -require-review-approval
    assert_inode "$destination" "$old_inode" "a refused reviewer check replaced the installed app"
    assert_app_is old
    assert_file_contains "$prod_db" "live database"
    assert_absent "$CASE_DIR/drain-calls"
    assert_absent "$CASE_DIR/defaults-calls"
    assert_absent "$checkpoint_dir"
    assert_absent "$destination.install-staging"
done

begin_update_case "an executing daemon whose new reviewer is approved updates" review-approved
mkdir -p "$state_dir"
printf 'live database\n' >"$prod_db"
export STUB_EXECUTION=running
execution_statuses "$EXECUTES" "$EXECUTES"
drain_statuses "$READY" "$LIFTED"
run_built_installer
assert_rc 0
assert_steps 'go build' 'execution status' 'check-database review' 'drain request' 'drain status' \
    'defaults read' 'defaults delete' pgrep snapshot 'defaults delete' "open $destination" \
    'drain status' 'execution status'
assert_app_is new

begin_update_case "a daemon that begins executing during the check is checked before the drain" \
    review-began-executing
mkdir -p "$state_dir"
printf 'live database\n' >"$prod_db"
export STUB_EXECUTION=running
export STUB_REVIEW_APPROVAL=refused
execution_statuses "$SERVES_ONLY" "$EXECUTES"
drain_statuses "$READY" "$LIFTED"
run_built_installer
unset STUB_REVIEW_APPROVAL
assert_rc 1
assert_contains "the reviewer approval wasn't checked with the database; checking it before the drain"
assert_steps 'go build' 'execution status' check-database 'execution status' 'check-database review'
assert_absent "$CASE_DIR/drain-calls"
assert_app_is old

begin_update_case "a daemon serving without execution updates without the reviewer check" \
    review-serving-only
mkdir -p "$state_dir"
printf 'live database\n' >"$prod_db"
export STUB_EXECUTION=running
export STUB_REVIEW_APPROVAL=refused
execution_statuses "$SERVES_ONLY"
drain_statuses "$READY" "$LIFTED"
run_built_installer
unset STUB_REVIEW_APPROVAL
assert_rc 0
assert_file_omits "$CASE_DIR/check-database-args" -require-review-approval
assert_omits "the running daemon executes"
assert_app_is new

begin_case "an unchanged executing daemon gets the ordinary database check" daemon-unchanged-executing
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_MARKER_SET=true
install_first_generation
rm -f "$CASE_DIR/execution-calls"
daemon_dir=$CASE_DIR/home/Library/Application\ Support/Freeside/daemon
mkdir -p "$daemon_dir"
printf 'live database\n' >"$daemon_dir/freeside.db"
export STUB_EXECUTION=running
export STUB_REVIEW_APPROVAL=refused
execution_statuses "$EXECUTES"
run_built_installer
unset STUB_EXECUTION STUB_REVIEW_APPROVAL
assert_rc 0
assert_steps 'go build' 'defaults read' check-database pgrep
assert_absent "$CASE_DIR/execution-calls"

# A first install that drained an executing daemon running elsewhere takes
# no checkpoint, but its new daemon must execute too.
begin_case "a first install replacing an executing daemon that doesn't execute fails" \
    execution-lost-first-install
destination=$CASE_DIR/Applications/Freeside.app
export STUB_BUILD_SUCCEEDS=true
export STUB_DRAIN=running
export STUB_EXECUTION=running
export FREESIDE_MAC_REOPEN_TIMEOUT=10
execution_statuses "$EXECUTES" "$SERVES_ONLY"
drain_statuses "$READY" "$LIFTED"
run_built_installer
assert_rc 1
assert_contains "no update checkpoint: a first install has no previous app to restore"
assert_contains "the new freesided serves without executing, and the daemon it
  replaced executed"
assert_omits "the new freesided is serving"
assert_steps 'go build' 'execution status' 'drain request' 'drain status' 'defaults read' \
    'defaults delete' pgrep 'defaults delete' 'new app daemon start' 'drain status' \
    'execution status' 'execution status'

# A checkpoint left before the swap never put the database at risk.
begin_update_case "a checkpoint left before its swap is removed" undo-stale-checkpoint
unset STUB_DRAIN
mkdir -p "$checkpoint_dir"
printf 'checkpoint\n' >"$checkpoint_dir/freeside.db"
run_built_installer
assert_rc 0
assert_contains "removed an update checkpoint a run left before its swap"
assert_absent "$checkpoint_dir"

# A failed checkpoint stops the install before the swap, with the drain
# canceled and nothing left behind.
begin_update_case "a failed checkpoint stops the install unchanged" undo-snapshot-fails
export STUB_SNAPSHOT_FAILS=true
old_inode=$(inode "$destination")
drain_statuses "$READY"
run_built_installer
assert_rc 1
assert_contains "could not checkpoint the prod database, so nothing was replaced"
assert_contains "canceled the drain; the installed daemon keeps serving"
assert_inode "$destination" "$old_inode" "a failed checkpoint replaced the installed app"
assert_absent "$checkpoint_dir"
}

targets_cases() {
# A state path bearing a JSON metacharacter must bind byte-for-byte. Here the
# state root carries a literal backslash before `t`; a raw interpolation into the `-json`
# fragment would let plutil decode `\t` into a tab and bind a path that is not
# the created directory. The exact-vector assertion pins the literal backslash,
# so dropping json_string's encoding reddens this case.
begin_case "state paths with a JSON metacharacter bind literally" json-metachar
export STUB_BUILD_SUCCEEDS=true
bs=$'\\'
meta_root="$CASE_DIR/state${bs}troot"
RUN_STATE_ROOT=$meta_root run_installer
assert_rc 0
agent=$CASE_DIR/Applications/Freeside.app/Contents/Library/LaunchAgents/ai.freeside.daemon.plist
meta_dir=$meta_root/daemon
assert_program_arguments "$agent" \
    freesided \
    -environment prod \
    -db "$meta_dir/freeside.db" \
    -state-dir "$meta_dir" \
    -listen 127.0.0.1:7331
# The override replaces the derived root outright.
assert_absent "$CASE_DIR/home/Library"

# A legal state path may itself contain "__FREESIDE_"; the guard must verify the
# bound values exactly, not reject that substring, or it would abort every
# install for such an operator. The old prefix guard reddens this case.
begin_case "state paths containing __FREESIDE_ install cleanly" freeside-substr
export STUB_BUILD_SUCCEEDS=true
sub_root="$CASE_DIR/__FREESIDE_root"
RUN_STATE_ROOT=$sub_root run_installer
assert_rc 0
agent=$CASE_DIR/Applications/Freeside.app/Contents/Library/LaunchAgents/ai.freeside.daemon.plist
sub_dir=$sub_root/daemon
assert_program_arguments "$agent" \
    freesided \
    -environment prod \
    -db "$sub_dir/freeside.db" \
    -state-dir "$sub_dir" \
    -listen 127.0.0.1:7331

# A control character (here a tab) is a legal pathname byte that `-json`
# rejects raw; json_string must encode it (\t) so the whole-array rewrite
# still installs, preserving the prior per-index `-string` behavior. The tab
# is mid-path so the line-based assertions read it intact. (Real plutil's JSON
# strictness is proven against json_string directly in the PR verification; the
# stub is lenient, so this case exercises the encode/decode plumbing.)
begin_case "state paths with a control character install cleanly" ctrl-char
export STUB_BUILD_SUCCEEDS=true
tab_root="$CASE_DIR/state"$'\t'"root"
RUN_STATE_ROOT=$tab_root run_installer
assert_rc 0
agent=$CASE_DIR/Applications/Freeside.app/Contents/Library/LaunchAgents/ai.freeside.daemon.plist
tab_dir=$tab_root/daemon
assert_program_arguments "$agent" \
    freesided \
    -environment prod \
    -db "$tab_dir/freeside.db" \
    -state-dir "$tab_dir" \
    -listen 127.0.0.1:7331

# The dev tier derives every identifier from its own row of the plan table,
# so a dev install sits beside the production one instead of replacing it.
# It also needs no --prod and no terminal: only prod is interlocked.
begin_case "dev install derives its own identity and leaves prod untouched" dev-install
export STUB_BUILD_SUCCEEDS=true
prod_app=$CASE_DIR/Applications/Freeside.app
make_recovery_app "$prod_app"
prod_inode=$(inode "$prod_app")
run_dev_installer
assert_rc 0
destination="$CASE_DIR/Applications/Freeside Dev.app"
agent_dir=$destination/Contents/Library/LaunchAgents
agent=$agent_dir/ai.freeside.daemon.dev.plist
dev_dir="$CASE_DIR/home/Library/Application Support/Freeside Dev/daemon"
assert_absent "$agent_dir/ai.freeside.daemon.plist"
assert_file_contains "$agent" "<string>ai.freeside.daemon.dev</string>"
assert_file_omits "$agent" "__FREESIDE_"
assert_program_arguments "$agent" \
    freesided \
    -environment dev \
    -db "$dev_dir/freeside.db" \
    -state-dir "$dev_dir" \
    -listen 127.0.0.1:7332
assert_file_contains "$agent" "$dev_dir/freesided.log"
assert_file_contains "$destination/Contents/Info.plist" "CFBundleIdentifier=ai.freeside.app.macos.dev"
assert_file_contains "$destination/Contents/Info.plist" "FreesideEnvironment=dev"
assert_file_contains "$destination/Contents/Info.plist" "CFBundleDisplayName=Freeside Dev"
assert_file_contains "$destination/Contents/Info.plist" "CFBundleName=Freeside Dev"
assert_file_contains "$destination/Contents/Info.plist" "CFBundleIconName=AppIconDev"
assert_file_contains "$CASE_DIR/xcodebuild-args" "FREESIDE_MAC_BUNDLE_ID=ai.freeside.app.macos.dev"
assert_file_contains "$CASE_DIR/xcodebuild-args" "FREESIDE_MAC_APP_ICON_NAME=AppIconDev"
assert_file_contains \
    "$destination/Contents/entitlements.fixture" \
    "keychain-access-groups.0=ABCDE12345.ai.freeside.app.macos.dev"
assert_file_contains \
    "$CASE_DIR/defaults-calls" \
    "after-build delete ai.freeside.app.macos.dev FreesideLaunchAgentRegistrationCurrent"
assert_file_omits \
    "$CASE_DIR/defaults-calls" \
    "delete ai.freeside.app.macos FreesideLaunchAgentRegistrationCurrent"
assert_inode "$prod_app" "$prod_inode" "a dev install replaced the production app"
assert_file_contains "$prod_app/Contents/marker" "old client"
assert_absent "$CASE_DIR/home/Library/Application Support/Freeside"
assert_contains "installed $destination"

# The Debug build has no installer step, so the project names each
# configuration itself: the ephemeral Debug app must not look like prod.
begin_case "the project names each Mac configuration's bundle" mac-bundle-names
for key in CFBundleDisplayName CFBundleName; do
    if grep -A1 -F "<key>$key</key>" "$MAC_INFO_PLIST" |
        grep -Fq "<string>\$(FREESIDE_MAC_DISPLAY_NAME)</string>"; then
        pass=$((pass + 1))
    else
        report_failure "expected $MAC_INFO_PLIST to bind $key to \$(FREESIDE_MAC_DISPLAY_NAME)"
    fi
done
# Each configuration's build settings are one pbxproj line, keyed here by
# the bundle ID: Debug is ephemeral; DebugProd and Release are prod.
assert_configuration_name() {
    local bundle_id_setting=$1
    local configurations=$2
    local name_setting=$3
    local lines
    lines=$(grep -F "$bundle_id_setting" "$XCODE_PROJECT" || true)
    if [[ $(grep -c . <<<"$lines") -eq "$configurations" ]] &&
        ! grep -Fvq "$name_setting" <<<"$lines"; then
        pass=$((pass + 1))
    else
        report_failure "expected $configurations configurations with $bundle_id_setting to set $name_setting"
    fi
}
assert_configuration_name "FREESIDE_MAC_BUNDLE_ID = ai.freeside.app.macos.ephemeral;" 1 \
    'FREESIDE_MAC_DISPLAY_NAME = "Freeside Ephemeral";'
assert_configuration_name "FREESIDE_MAC_BUNDLE_ID = ai.freeside.app.macos;" 2 \
    "FREESIDE_MAC_DISPLAY_NAME = Freeside;"

# A script or agent that omits the tier must not replace the operator's real
# client. The refusal comes before anything touches the install paths: an
# interrupted install that the next real run would restore stays put.
begin_case "prod refuses a caller with no terminal unless --prod confirms it" prod-interlock
destination=$CASE_DIR/Applications/Freeside.app
superseded=$destination.install-superseded
make_recovery_app "$superseded"
for target_args in "" prod; do
    # shellcheck disable=SC2086 # the empty tier must vanish, not pass ""
    run_installer_raw $target_args --daemon-path "$CASE_DIR/freesided"
    assert_rc 1
    assert_contains "refusing to replace the production install without a terminal"
    assert_exists "$superseded"
    assert_absent "$destination"
    assert_absent "$CASE_DIR/defaults-calls"
    assert_absent "$CASE_DIR/xcodebuild-called"
    assert_absent "$CASE_DIR/home/Library"
done
run_installer_raw prod --prod --daemon-path "$CASE_DIR/freesided"
assert_contains "restored an install interrupted before replacement"
assert_exists "$CASE_DIR/xcodebuild-called"

run_rejected_target_case() {
    begin_case "$1" "$2"
    local expected=$3
    shift 3
    RUN_STATE_ROOT=${REJECTED_STATE_ROOT:-} run_installer_raw "$@" \
        --daemon-path "$CASE_DIR/freesided"
    assert_rc 1
    assert_contains "$expected"
    assert_absent "$CASE_DIR/xcodebuild-called"
    assert_absent "$CASE_DIR/defaults-calls"
}
run_rejected_target_case "an unknown target is refused" target-unknown \
    "unknown argument: staging" staging
run_rejected_target_case "--prod does not confirm the dev target" target-prod-dev \
    "--prod confirms only the prod target, not dev" dev --prod
run_rejected_target_case "a second target is refused" target-twice \
    "the target was given twice: dev and prod" dev prod
for listen in 100.63.0.1:7331 100.128.0.1:7331 100.64.0.256:7331 100.64.0.1:7332; do
    run_rejected_target_case "--listen refuses $listen" "listen-reject-${listen//[^0-9a-z]/-}" \
        "--listen must be 127.0.0.1:7331 or this Mac's Tailscale IPv4 address at port 7331: $listen" \
        --prod --listen "$listen"
done
run_rejected_target_case "--listen applies only to prod" listen-dev \
    "--listen applies only to the prod target" dev --listen 127.0.0.1:7332
REJECTED_STATE_ROOT=relative/root run_rejected_target_case \
    "a relative state root is refused" state-root-relative \
    "FREESIDE_MAC_STATE_ROOT must be absolute: relative/root" dev
}

url_validation_cases() {
# The marker goes only once the old app is stopped, so a failed build leaves
# the running daemon's registration alone (#3106).
begin_case "a build failure leaves the registration marker alone" 30
run_installer
assert_rc 1
assert_contains "build failed"
assert_absent "$CASE_DIR/defaults-calls"

has_real_swift=false
if [[ -n "$REAL_SWIFT" ]] && "$REAL_SWIFT" --version >/dev/null 2>&1; then
    has_real_swift=true
fi

run_rejected_url_case() {
    local name=$1
    local slug=$2
    local value=$3
    begin_case "$name" "$slug"
    if [[ "$has_real_swift" != true ]]; then
        skip=$((skip + 1))
        echo "SKIP [$CASE]: no real Swift toolchain; macOS CI runs this case"
        return
    fi
    destination=$CASE_DIR/Applications/Freeside.app
    run_installer --server-url "$value"
    assert_rc 1
    assert_contains "--server-url is not an http(s) URL with a host"
    assert_absent "$destination"
    assert_absent "$CASE_DIR/xcodebuild-called"
}

run_accepted_url_case() {
    local name=$1
    local slug=$2
    local value=$3
    begin_case "$name" "$slug"
    if [[ "$has_real_swift" != true ]]; then
        skip=$((skip + 1))
        echo "SKIP [$CASE]: no real Swift toolchain; macOS CI runs this case"
        return
    fi
    run_installer --server-url "$value"
    assert_rc 1
    assert_contains "build failed"
    assert_exists "$CASE_DIR/xcodebuild-called"
}

run_rejected_url_case "server URL rejects port zero" url-reject-0 \
    "http://localhost:0"
run_rejected_url_case "server URL rejects port 65536" url-reject-65536 \
    "http://localhost:65536"
run_rejected_url_case "server URL rejects an overflowing port" url-reject-overflow \
    "http://localhost:18446744073709551616"
run_rejected_url_case "server URL rejects a leading-zero port" url-reject-leading-zero \
    "http://localhost:0080"
run_rejected_url_case "server URL rejects an unmatched IPv6 bracket" url-reject-bracket \
    "http://["
run_rejected_url_case "server URL rejects a missing host" url-reject-host \
    "http://"
run_rejected_url_case "server URL rejects a non-http scheme" url-reject-scheme \
    "ftp://x"
run_rejected_url_case "server URL rejects an empty flag value" url-reject-empty ""

run_accepted_url_case "server URL accepts port 65535" url-accept-65535 \
    "http://localhost:65535"
run_accepted_url_case "server URL accepts portless https with a path" url-accept-path \
    "https://example.com/api/v1"
run_accepted_url_case "server URL accepts a bracketed IPv6 host" url-accept-ipv6 \
    "http://[::1]:8080"

run_case_with_fresh_counts_against() {
    local INSTALLER=$1
    local pass=0
    local fail=0
    local skip=0
    shift
    "$@"
    [[ "$fail" -eq 0 ]]
}

run_target_against_mutant() {
    local mutant=$1
    local target=$2
    shift 2
    set +e
    (
        set -e
        run_case_with_fresh_counts_against "$mutant" "$@"
    ) >"$CASE_DIR/mutant-case.log" 2>&1
    local mutant_rc=$?
    set -e
    if [[ "$mutant_rc" -ne 0 ]] &&
        grep -Fq "FAIL [$target]" "$CASE_DIR/mutant-case.log"; then
        pass=$((pass + 1))
    else
        OUT=$(tail -40 "$CASE_DIR/mutant-case.log")
        report_failure "mutant did not fail the target case [$target]"
    fi
}

mutation_cases_skipped_here() {
    if [[ "${FREESIDE_TEST_REAL_RENAME:-false}" == true ]]; then
        skip=$((skip + 1))
        echo "SKIP [$CASE]: mutation cases run in the Linux scripts / lint and test job"
        return 0
    fi
    return 1
}

begin_case "rollback mutation makes its target case fail" can-go-red-rollback
if ! mutation_cases_skipped_here; then
    mkdir "$CASE_DIR/mutant"
    mutant=$CASE_DIR/mutant/install-mac-app.sh
    mutant_transaction=$CASE_DIR/mutant/mac-update-transaction.sh
    cp "$INSTALLER" "$mutant"
    sed "s/^        mv \"\\\$superseded\" \"\\\$destination\" &&$/        true \&\&/" \
        "$TRANSACTION" >"$mutant_transaction"
    if cmp -s "$TRANSACTION" "$mutant_transaction" ||
        ! grep -Fxq "        true &&" "$mutant_transaction" ||
        ! bash -n "$mutant_transaction"; then
        report_failure "rollback mutation anchor did not match the update transaction"
    else
        pass=$((pass + 1))
    fi
    run_target_against_mutant "$mutant" \
        "update verification failure restores the previous inode" \
        run_update_verification_rollback_case can-go-red-rollback-target
fi

begin_case "URL-validator mutation makes its target case fail" can-go-red-url
if mutation_cases_skipped_here; then
    :
elif [[ "$has_real_swift" != true ]]; then
    skip=$((skip + 1))
    echo "SKIP [$CASE]: no real Swift toolchain; the Linux scripts / lint and test job runs this case"
else
    mkdir "$CASE_DIR/mutant"
    mutant=$CASE_DIR/mutant/install-mac-app.sh
    cp "$TRANSACTION" "$CASE_DIR/mutant/"
    sed "s/^if \\[\\[ \"\\\$server_url_given\" == true \\]\\] && ! swift -e /if false \&\& ! swift -e /" \
        "$INSTALLER" >"$mutant"
    if cmp -s "$INSTALLER" "$mutant" || ! bash -n "$mutant"; then
        report_failure "URL-validator mutation anchor did not match the installer"
    else
        pass=$((pass + 1))
    fi
    run_target_against_mutant "$mutant" "server URL rejects port zero" \
        run_rejected_url_case "server URL rejects port zero" \
        can-go-red-url-target "http://localhost:0"
fi
}

CASE_GROUP_SECONDS='interrupted_installs:5 daemon_builds:8 unchanged_daemon:13 drain_waits:9 absent_daemon:11 update_undo:10 interrupted_updates:15 undo_resumes:6 executing_daemon:16 targets:4 url_validation:35'

run_case_group() {
    case $1 in
    interrupted_installs) interrupted_installs_cases ;;
    daemon_builds) daemon_builds_cases ;;
    unchanged_daemon) unchanged_daemon_cases ;;
    drain_waits) drain_waits_cases ;;
    absent_daemon) absent_daemon_cases ;;
    update_undo) update_undo_cases ;;
    interrupted_updates) interrupted_updates_cases ;;
    undo_resumes) undo_resumes_cases ;;
    executing_daemon) executing_daemon_cases ;;
    targets) targets_cases ;;
    url_validation) url_validation_cases ;;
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
            run_case_group "$group"
            printf '%s %s %s\n' "$pass" "$fail" "$skip" >"$RESULTS/$group.counts"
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

for group in $(tr ' ' '\n' <<<"$CASE_GROUP_SECONDS" | cut -d: -f1); do
    cat "$RESULTS/$group.log"
    if read -r group_pass group_fail group_skip <"$RESULTS/$group.counts"; then
        pass=$((pass + group_pass))
        fail=$((fail + group_fail))
        skip=$((skip + group_skip))
    else
        fail=$((fail + 1))
        echo "FAIL [$group]: the case group ended before it reported its counts"
    fi
done

echo "$pass assertions passed, $fail failed, $skip skipped"
[[ "$fail" -eq 0 ]]
