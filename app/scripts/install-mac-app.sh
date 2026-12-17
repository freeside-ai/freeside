#!/usr/bin/env bash
# install-mac-app.sh — install and update FreesideMac as the operator's
# real client (plan §10, issue #444).
#
# Usage: install-mac-app.sh [dev|prod] [--prod] [--daemon-path <absolute-path>]
#                           [--server-url <url>] [--listen <address>]
#                           [--launch] [--force]
#
# The target is an environment tier (plan "Environments: Prod, Dev, and
# Ephemeral"; default prod). Each tier derives its own identity, so the two
# installs coexist and never replace each other:
#
#   tier  app                 bundle ID                  LaunchAgent label       port
#   prod  Freeside.app        ai.freeside.app.macos      ai.freeside.daemon      7331
#   dev   Freeside Dev.app    ai.freeside.app.macos.dev  ai.freeside.daemon.dev  7332
#
# The prod target replaces the operator's real client and daemon, so it runs
# only from an interactive terminal or with an explicit --prod; a script or
# agent with no TTY cannot reach it by omitting the tier.
#
# Builds the Release product with automatic provisioning, signs it with a
# stable Apple Development identity, and
# installs or replaces the tier's app at a fixed path. Re-running it after
# a source change updates the installed app in place without disturbing
# the Data Protection Keychain-held device credential: the provisioned App ID
# prefix and bundle identifier stay fixed across runs, while the Team ID is
# verified independently. A valid legacy file-based credential is migrated
# once by the app; that transition may present one final legacy ACL prompt,
# while later launches are silent.
#
# --server-url persists the daemon URL into the installed app's
# preferences (`AppSession.fromEnvironment` reads `FreesideServerURL`
# from UserDefaults), so the app reaches the operator's daemon when it
# is launched from the Dock rather than with launch arguments.
#
# --listen sets the prod daemon's -listen address: 127.0.0.1:7331, or this
# Mac's Tailscale IPv4 address at port 7331 (in 100.64.0.0/10) so a paired
# iPhone reaches the daemon over the tailnet (#2083). Without it, an update
# keeps the installed prod daemon's address, and a first install listens on
# loopback. The daemon checks at start that Tailscale reports the address; if
# Tailscale has not connected yet it waits up to a minute, then serves on
# loopback with a card rather than exit. The dev tier always listens on
# loopback. The daemon asks a root tailscaled over its socket (Homebrew's
# system daemon), else runs the Tailscale app's CLI or a root-owned
# /usr/local/bin/tailscale by path; it never runs Homebrew's tailscale binary.
# The LaunchAgent gives the daemon a PATH (daemon_path_env) of system
# directories only.
#
# The installer builds freesided from this checkout with
# `go build -trimpath -buildvcs=false`, GOFLAGS cleared, and GOWORK=off,
# so the same sources give the same bytes from any checkout, and copies it
# into the app bundle before the app receives its final code-signature
# seal. The build is stamped with
# `-ldflags "-X main.version=<name> -X main.launcherBuild=<hash>"`:
# `main.version` is the daemon build name the daemon reports (the last commit
# that changed daemon/, `git log -1 --format=%H HEAD -- daemon`, with
# -dirty for uncommitted or untracked changes under daemon/), and
# `main.launcherBuild` is the launcher build hash computed by
# `go run ./cmd/freeside-launcher-build` over the host launcher's source
# closure, which a cordon host's hello compares (other_build). Both change
# only when their sources do, so an app-only update still leaves the
# daemon's bytes unchanged. It assumes a full checkout; in a shallow one the
# last daemon commit can read as the shallow boundary. --daemon-path
# supplies a binary to use instead. The bundle's Info.plist records the
# checkout's commit (FreesideBuildCommit, with -dirty for any uncommitted
# change), the build name and launcher build hash (FreesideDaemonBuild and
# FreesideLauncherBuild, only when the installer built the daemon), and the
# sha256 of the unsigned daemon (FreesideDaemonDigest).
#
# An update that leaves the daemon unchanged (same digest, LaunchAgent, and
# signing requirement, with the registration marker set) keeps it running and
# replaces the app only. An update that changes it drains the running daemon
# first: it prints the installed and new commits, asks the daemon to start no
# new work (`freesided drain`), names what it waits on, each blocker by kind
# and ID when the daemon can, and swaps only once the daemon reports it is
# ready to restart; then it opens the new app, whose
# daemon starts on the new build and lifts the drain. When the new daemon has
# the running daemon's launcher build and stage intent format, the swap
# doesn't wait for running cordoned launches (`freesided drain -status
# -update-target`): the new build collects them, and the installer says how
# many keep running. If either differs or is missing, or either daemon is too
# old to compare both, the swap waits for every launch. --force
# drains with `freesided drain -force`, which cancels running
# implementations and re-runs them after the drain lifts. When every
# blocker it shows has held for 600 seconds, the wait warns once that the
# drain looks
# stuck and says how to recover (interrupt, check that no real work would be
# cut short, stop the daemon from the Freeside menu, and re-run, which skips
# the drain), and keeps waiting (#4786). A failure or
# interrupt before the new app verifies cancels the drain, so the old
# install keeps serving. A killed
# install can leave the drain in force: open the new app if it is in place,
# otherwise re-run the installer or lift the drain with
# `freesided drain -cancel -db <tier database>`.
#
# A changed daemon that drained is also checkpointed before the swap
# (issue #3108): a `freesided snapshot` of the tier's database, the new
# daemon, and their digests go into <state dir>/update-checkpoint, an
# owner-only directory, and the replaced app is kept beside the new one.
# After opening the new app the installer waits up to
# FREESIDE_MAC_REOPEN_TIMEOUT seconds (default 300) for the new daemon to
# serve with the drain lifted. The wait ends one of three ways:
#
# - It serves and its start checks end. The checkpoint and the replaced app
#   are deleted. When the replaced daemon reported that it executes
#   (`freesided execution status`), the new one must report the same, or the
#   installer keeps the new build, restores nothing (the drain has lifted),
#   and exits nonzero (#3999).
# - It is still checking (#4724). A new build lifts the drain when it begins
#   serving, before its start checks, so the installer waits until
#   `execution status` stops reporting "checking". At the limit, when the
#   daemon's answer or freesided.log shows the lift and one process has since
#   held freeside.db.daemon.lock for about a minute, the installer leaves the
#   daemon running, deletes the checkpoint and the replaced app, says that it
#   hasn't confirmed that the daemon executes, and exits 0. It allows one
#   replaced process after it sees the lift, and checks for up to two minutes
#   past the limit.
# - It failed. The installer stops the daemon, runs `freesided undo-update` to
#   put the checkpointed database back, restores the replaced app, starts it,
#   cancels the drain, and exits nonzero naming the step that failed. A log
#   the installer can't read counts as a drain that never lifted, and
#   undo-update decides: it refuses once the new build lifted the drain, so a
#   build that reopened is never downgraded; the installer then starts the
#   new daemon again and says so.
#
# A run killed after the swap leaves the checkpoint, and the next run finishes
# the check or the undo before anything else. When that check finds the daemon
# still checking, the run installs nothing and exits nonzero.
#
# No checkpoint is taken for a first install, an unchanged daemon, or a tier
# with no running daemon. On the two paths that change the daemon without a
# checkpoint (a first install and a tier with no running daemon), the
# installer starts the new daemon itself and waits up to
# FREESIDE_MAC_REOPEN_TIMEOUT seconds for it to serve, exiting nonzero with
# its last start error from freesided.log if it does not.
#
# Signing identity, in resolution order:
#   FREESIDE_MAC_SIGNING_IDENTITY  explicit Apple Development identity, by
#                                  name or SHA-1 hash
#   otherwise                      the sole "Apple Development:" identity
#                                  in the login keychain (Xcode's free
#                                  personal team mints one once an Apple
#                                  ID is added under Settings > Accounts)
#
# Ad-hoc signing is rejected: it cannot carry the profile-authorized private
# Keychain access group that the installed operator client requires.
#
# Environment:
#   FREESIDE_MAC_INSTALL_DIR  install root (default: ~/Applications)
#   FREESIDE_MAC_BUILD_DIR    derived data (default: app/DerivedData/mac-install-<tier>)
#   FREESIDE_MAC_STATE_ROOT   absolute tier state root (default:
#                             ~/Library/Application Support/<app name>); the
#                             daemon's state directory is <root>/daemon
#   FREESIDE_MAC_REOPEN_TIMEOUT  seconds to wait for the new daemon to serve
#                             (default 300); after a checkpointed update the
#                             wait can run two minutes longer
#
# The steps after the build (the database check, drain, checkpoint, swap, and
# recovery) are mac-update-transaction.sh, which a release install's own
# updater shares; its header states their guarantees.
#
# Requires: macOS, Xcode, jq, and Go unless --daemon-path is given.
set -euo pipefail

app_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo_root="$(dirname "$app_dir")"
# shellcheck source=app/scripts/mac-update-transaction.sh
source "$(dirname "${BASH_SOURCE[0]}")/mac-update-transaction.sh"

target=""
prod_confirmed=false
server_url=""
server_url_given=false
daemon_path=""
daemon_path_given=false
launch_after_install=false
force_drain=false
listen_flag=""
listen_given=false

die() {
    echo "install-mac-app: $1" >&2
    exit 1
}

# Encode a value as the contents of a JSON double-quoted string for `plutil
# -json`, which parses its argument as JSON. A raw path is otherwise decoded,
# not taken literally: a backslash before a JSON escape letter (a legal
# `…\troot`) would bind a different byte, a double quote could terminate the
# string early and inject arguments, and a control byte (a legal newline, tab,
# or carriage return in a pathname) is illegal raw in JSON, so it would abort
# the whole-array rewrite that the prior per-index `-string` op tolerated
# (#762). A complete encoder keeps every bound path byte-identical to the
# created directory. Iteration is byte-wise (LC_ALL=C) so multibyte UTF-8
# passes through unchanged, which is valid inside a JSON string; a NUL cannot
# occur (illegal in a pathname and unrepresentable in a shell variable), and a
# byte read as signed by printf falls through to raw passthrough.
json_string() {
    local s=$1 out='' i c ord hex bs=$'\\'
    local LC_ALL=C
    for ((i = 0; i < ${#s}; i++)); do
        c=${s:i:1}
        case "$c" in
        "$bs") out+="$bs$bs" ;;
        '"') out+="$bs"'"' ;;
        *)
            printf -v ord '%d' "'$c"
            if ((ord >= 0 && ord < 32)); then
                case "$ord" in
                8) out+='\b' ;;
                9) out+='\t' ;;
                10) out+='\n' ;;
                12) out+='\f' ;;
                13) out+='\r' ;;
                *)
                    printf -v hex '\\u%04x' "$ord"
                    out+=$hex
                    ;;
                esac
            else
                out+=$c
            fi
            ;;
        esac
    done
    printf '%s' "$out"
}

# The PATH the daemon's LaunchAgent sets: system directories only, so git
# resolves to /usr/bin/git and no name the daemon or its children look up
# comes from a directory a cordoned run on this host could write, such as
# /opt/homebrew/bin (#3664). The daemon reads Tailscale's addresses from a
# root tailscaled's socket or a root-owned Tailscale CLI, never from PATH.
# The plist template carries it; the installer verifies it, rather than
# relying on launchd's default.
daemon_path_env="/usr/bin:/bin:/usr/sbin:/sbin"

# A prod listen address the installer accepts: loopback, or a Tailscale IPv4
# address (100.64.0.0/10), at prod's port. The iOS app permits cleartext HTTP
# only to that range, so an IPv6 or MagicDNS address would not reach it.
valid_prod_listen() {
    [[ "$1" == 127.0.0.1:7331 ]] && return 0
    [[ "$1" =~ ^100\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2}):7331$ ]] || return 1
    ((BASH_REMATCH[1] >= 64 && BASH_REMATCH[1] <= 127 && BASH_REMATCH[2] <= 255 && BASH_REMATCH[3] <= 255))
}

print_stuck_drain_recovery() {
    cat <<RECOVER
  The installer keeps waiting. To recover, interrupt it (Ctrl-C), which
  cancels the drain, then check that no real work would be cut short:
    "$bundled_daemon" inspect -db "$db_path"
  If the daemon cannot drain, stop it from the Freeside menu and run
  this installer again. With no daemon running, the installer skips the
  drain and takes no update checkpoint.
RECOVER
}

[[ "$(uname)" == "Darwin" ]] || die "requires macOS"

while [[ $# -gt 0 ]]; do
    case "$1" in
    --daemon-path)
        [[ $# -ge 2 ]] || die "--daemon-path needs an absolute executable path"
        daemon_path="$2"
        daemon_path_given=true
        shift 2
        ;;
    --server-url)
        [[ $# -ge 2 ]] || die "--server-url needs a URL"
        server_url="$2"
        server_url_given=true
        shift 2
        ;;
    --listen)
        [[ $# -ge 2 ]] || die "--listen needs an address"
        listen_flag="$2"
        listen_given=true
        shift 2
        ;;
    --launch)
        launch_after_install=true
        shift
        ;;
    --force)
        force_drain=true
        shift
        ;;
    --prod)
        prod_confirmed=true
        shift
        ;;
    dev | prod)
        [[ -z "$target" ]] || die "the target was given twice: $target and $1"
        target="$1"
        shift
        ;;
    *)
        die "unknown argument: $1"
        ;;
    esac
done

target="${target:-prod}"
[[ "$prod_confirmed" == false || "$target" == prod ]] ||
    die "--prod confirms only the prod target, not $target"
# The tier table (plan "Derived identifiers"). FreesideEnvironment.swift is
# the app's copy; nothing else writes these strings.
case "$target" in
prod)
    bundle_id="ai.freeside.app.macos"
    display_name="Freeside"
    bundle_name="Freeside"
    app_icon_name="AppIcon"
    daemon_label="ai.freeside.daemon"
    listen_addr="127.0.0.1:7331"
    ;;
dev)
    bundle_id="ai.freeside.app.macos.dev"
    display_name="Freeside Dev"
    bundle_name="Freeside Dev"
    app_icon_name="AppIconDev"
    daemon_label="ai.freeside.daemon.dev"
    listen_addr="127.0.0.1:7332"
    ;;
esac
install_dir="${FREESIDE_MAC_INSTALL_DIR:-$HOME/Applications}"
build_dir="${FREESIDE_MAC_BUILD_DIR:-$app_dir/DerivedData/mac-install-$target}"
state_root="${FREESIDE_MAC_STATE_ROOT:-$HOME/Library/Application Support/$display_name}"
[[ "$state_root" == /* ]] ||
    die "FREESIDE_MAC_STATE_ROOT must be absolute: $state_root"
configure_update_transaction install-mac-app "$target" "$install_dir/$display_name.app" \
    "$bundle_id" "$daemon_label" "$state_root/daemon" \
    "re-run the installer" "Re-run the installer"

if [[ "$listen_given" == true ]]; then
    [[ "$target" == prod ]] || die "--listen applies only to the prod target"
    valid_prod_listen "$listen_flag" ||
        die "--listen must be 127.0.0.1:7331 or this Mac's Tailscale IPv4 address at port 7331: $listen_flag"
    listen_addr="$listen_flag"
elif [[ "$target" == prod ]]; then
    # An update keeps the address the installed daemon listens on, so
    # re-running the installer never cuts a paired iPhone off.
    installed_agent="$destination/Contents/Library/LaunchAgents/$daemon_label.plist"
    if [[ -f "$installed_agent" ]] &&
        [[ "$(plutil -extract ProgramArguments.7 raw -o - "$installed_agent" 2>/dev/null)" == -listen ]]; then
        installed_listen=$(plutil -extract ProgramArguments.8 raw -o - "$installed_agent" 2>/dev/null || true)
        if valid_prod_listen "$installed_listen"; then
            listen_addr="$installed_listen"
        else
            echo "install-mac-app: the installed daemon's listen address is not one this installer sets; using $listen_addr" >&2
        fi
    fi
fi

if [[ "$daemon_path_given" == true ]]; then
    [[ "$daemon_path" == /* ]] || die "--daemon-path must be absolute: $daemon_path"
    [[ -f "$daemon_path" && -x "$daemon_path" ]] ||
        die "--daemon-path is not an executable file: $daemon_path"
else
    command -v go >/dev/null 2>&1 ||
        die "go is required to build freesided; install Go or pass --daemon-path"
fi
command -v jq >/dev/null 2>&1 ||
    die "jq is required to read the daemon's restart readiness; it ships with macOS 15 and later"

# The daemon URL becomes a durable preference of the installed app, so a
# malformed one would strand every later launch on the mock composition
# with no visible error: AppSession.fromEnvironment falls through to the
# mock when URL(string:) returns nil. Validate with the client's own
# parser rather than a pattern, because a pattern drifts from Foundation
# (`http://[` and `http://%` look well-formed and parse to nil), and
# require the host AppSession.deploymentKey needs. The port is checked
# against the raw text rather than against `url.port`, because Foundation
# reports a nil port for both an omitted one and an unparseable one
# (`:18446744073709551616` overflows Int), so trusting nil-means-absent
# accepts exactly the values it should reject. Requiring the canonical
# rendering to match the raw digits also rejects `:0080`, and the 1–65535
# bound matches what DeviceNtfySubscription enforces on the other URL the
# client stores.
# Keyed on whether the flag was passed, not on emptiness: an empty
# expansion (`--server-url "$UNSET_VAR"`) is a requested binding that
# cannot be honoured, and skipping both validation and the write would
# install successfully while silently ignoring it.
if [[ "$server_url_given" == true ]] && ! swift -e 'import Foundation
guard CommandLine.arguments.count > 1 else { exit(1) }
let raw = CommandLine.arguments[1]
guard let url = URL(string: raw),
    let scheme = url.scheme?.lowercased(),
    scheme == "http" || scheme == "https",
    let host = url.host, !host.isEmpty,
    let schemeEnd = raw.range(of: "://")?.upperBound
else { exit(1) }
let authority = raw[schemeEnd...].prefix { ch in !"/?#".contains(ch) }
let afterHost =
    authority.hasPrefix("[")
    ? authority.lastIndex(of: "]").map { bracket in
        authority[authority.index(after: bracket)...]
    } ?? ""
    : authority.drop(while: { ch in ch != ":" })
if afterHost.hasPrefix(":") {
    let digits = String(afterHost.dropFirst())
    guard let port = url.port, (1...65535).contains(port), String(port) == digits
    else { exit(1) }
}' "$server_url" >/dev/null 2>&1; then
    die "--server-url is not an http(s) URL with a host: $server_url"
fi
# After every argument check and before anything touches the install or state
# paths: a caller with no terminal must say --prod to replace the operator's
# real client.
if [[ "$target" == prod && "$prod_confirmed" == false && ! -t 0 ]]; then
    die "refusing to replace the production install without a terminal;
  pass --prod to confirm, or install the dev target (install-mac-app.sh dev)"
fi

restore_interrupted_install
resolve_pending_update

resolve_identity() {
    if [[ -n "${FREESIDE_MAC_SIGNING_IDENTITY:-}" ]]; then
        if [[ "$FREESIDE_MAC_SIGNING_IDENTITY" == - || \
            "$FREESIDE_MAC_SIGNING_IDENTITY" =~ ^[0-9A-Fa-f]{40}$ ]]; then
            printf '%s' "$FREESIDE_MAC_SIGNING_IDENTITY"
            return
        fi
        local matches match_count
        matches="$(security find-identity -v -p codesigning 2>/dev/null |
            awk -v want="$FREESIDE_MAC_SIGNING_IDENTITY" '
                {
                    hash = $2
                    name = $0
                    sub(/^[^"]*"/, "", name)
                    sub(/"[^"]*$/, "", name)
                    if (name == want && length(hash) == 40 &&
                        hash ~ /^[[:xdigit:]]+$/) print hash
                }
            ')"
        match_count=0
        if [[ -n "$matches" ]]; then
            match_count=$(printf '%s\n' "$matches" | wc -l | tr -d ' ')
        fi
        [[ "$match_count" -eq 1 ]] ||
            die "the requested signing identity '$FREESIDE_MAC_SIGNING_IDENTITY' did not resolve to exactly one certificate; use its SHA-1 fingerprint"
        printf '%s' "$matches"
        return
    fi
    local candidates
    candidates="$(security find-identity -v -p codesigning 2>/dev/null |
        awk '
            {
                hash = $2
                name = $0
                sub(/^[^"]*"/, "", name)
                sub(/"[^"]*$/, "", name)
                if (name ~ /^Apple Development: / && length(hash) == 40 &&
                    hash ~ /^[[:xdigit:]]+$/) print hash "\t" name
            }
        ')"
    local count=0
    if [[ -n "$candidates" ]]; then
        count="$(printf '%s\n' "$candidates" | wc -l | tr -d ' ')"
    fi
    case "$count" in
    1) printf '%s' "${candidates%%[[:space:]]*}" ;;
    0)
        die "no 'Apple Development' signing identity found. Add an Apple ID in
  Xcode > Settings > Accounts to mint one from the free personal team, or set
  FREESIDE_MAC_SIGNING_IDENTITY to an Apple Development identity."
        ;;
    *)
        die "several 'Apple Development' identities found; set
  FREESIDE_MAC_SIGNING_IDENTITY to the one to use:
$(printf '%s\n' "$candidates" | sed 's/^/    /')"
        ;;
    esac
}

identity_certificate() {
    if [[ "$1" =~ ^[0-9A-Fa-f]{40}$ ]]; then
        security find-certificate -a -Z -p 2>/dev/null |
            awk -v want="$1" '
                /^SHA-1 hash:/ { sel = (toupper($NF) == toupper(want)); next }
                /^SHA-256 hash:/ { next }
                sel
            '
        return
    fi
    security find-certificate -c "$1" -p 2>/dev/null
}

team_id_of_identity() {
    identity_certificate "$1" |
        openssl x509 -noout -subject -nameopt multiline 2>/dev/null |
        sed -n 's/^[[:space:]]*organizationalUnitName[[:space:]]*=[[:space:]]*//p' |
        head -1
}

require_plist_value() {
    local plist=$1 key=$2 expected=$3 description=$4 actual
    actual=$(plist_value "$plist" "$key") ||
        die "$description is missing from $plist"
    [[ "$actual" == "$expected" ]] ||
        die "$description is '$actual', expected '$expected'"
}

profile_authorizes() {
    local authorization=$1 expected=$2 prefix
    [[ "$authorization" == "$expected" ]] && return 0
    [[ "$authorization" == *\* ]] || return 1
    prefix=${authorization%\*}
    [[ "$prefix" != *\* && "$expected" == "$prefix"* ]]
}

require_plist_authorization() {
    local plist=$1 key=$2 expected=$3 description=$4 actual
    actual=$(plist_value "$plist" "$key") ||
        die "$description is missing from $plist"
    profile_authorizes "$actual" "$expected" ||
        die "$description is '$actual', which does not authorize '$expected'"
}

require_plist_array_authorization() {
    local plist=$1 key=$2 expected=$3 description=$4 actual index=0
    while actual=$(plist_value "$plist" "$key.$index"); do
        profile_authorizes "$actual" "$expected" && return 0
        index=$((index + 1))
    done
    ((index > 0)) || die "$description is missing from $plist"
    die "$description does not authorize '$expected'"
}

require_profile_signer() {
    local profile_plist=$1
    local profile_certificate="$build_dir/FreesideMac.profile-signer.cer"
    local encoded_certificate index=0
    while encoded_certificate=$(plist_value \
        "$profile_plist" "DeveloperCertificates.$index"); do
        [[ -n "$encoded_certificate" && \
            "$encoded_certificate" =~ ^([A-Za-z0-9+/]{4})*([A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$ ]] ||
            die "the profile has a malformed developer certificate at index $index"
        printf '%s' "$encoded_certificate" |
            openssl base64 -d -A -out "$profile_certificate" 2>/dev/null ||
            die "the profile has a malformed developer certificate at index $index"
        cmp -s "$signing_certificate" "$profile_certificate" && return
        index=$((index + 1))
    done
    ((index > 0)) ||
        die "the profile has no authorized developer certificates: $profile_plist"
    die "the selected signing certificate is not authorized by $profile_plist"
}

verify_installed_app() {
    verify_provisioned_app "$1" "$build_dir/FreesideMac.installed.entitlements"
}

verify_provisioned_app() {
    local candidate=$1 entitlements=$2
    local profile="$candidate/Contents/embedded.provisionprofile"
    local profile_plist="$build_dir/FreesideMac.verified-profile.plist"
    local application_prefix application_identifier

    codesign --verify --strict "$candidate" ||
        die "the app failed signature verification: $candidate"
    codesign --display --entitlements :- "$candidate" >"$entitlements" 2>/dev/null ||
        die "could not read the app's signed entitlements: $candidate"
    [[ -s "$entitlements" ]] ||
        die "the app has no signed entitlements: $candidate"
    [[ -f "$profile" ]] ||
        die "the app has no embedded provisioning profile: $candidate"
    security cms -D -i "$profile" >"$profile_plist" 2>/dev/null ||
        die "could not decode the app's embedded provisioning profile: $candidate"
    require_profile_signer "$profile_plist"

    application_prefix=$(plist_value "$profile_plist" ApplicationIdentifierPrefix.0) ||
        die "the profile application-identifier prefix is missing from $profile_plist"
    [[ "$application_prefix" =~ ^[A-Z0-9]{10}$ ]] ||
        die "the profile application-identifier prefix is '$application_prefix', expected a 10-character identifier"
    application_identifier="$application_prefix.$bundle_id"

    require_plist_value "$entitlements" 'com\.apple\.application-identifier' \
        "$application_identifier" "the signed application identifier"
    require_plist_value "$entitlements" 'com\.apple\.developer\.team-identifier' \
        "$team_id" "the signed team identifier"
    require_plist_value "$entitlements" keychain-access-groups.0 \
        "$application_identifier" "the signed Keychain access group"
    if plist_value "$entitlements" keychain-access-groups.1 >/dev/null; then
        die "the app has an unexpected additional Keychain access group"
    fi

    require_plist_value "$profile_plist" TeamIdentifier.0 \
        "$team_id" "the profile Team ID"
    require_plist_value \
        "$profile_plist" 'Entitlements.com\.apple\.developer\.team-identifier' \
        "$team_id" "the profile-authorized team identifier"
    require_plist_authorization \
        "$profile_plist" 'Entitlements.com\.apple\.application-identifier' \
        "$application_identifier" \
        "the profile-authorized application identifier"
    require_plist_array_authorization \
        "$profile_plist" Entitlements.keychain-access-groups \
        "$application_identifier" \
        "the profile-authorized Keychain access group"
}

identity="$(resolve_identity)"
if [[ "$identity" == "-" ]]; then
    die "ad-hoc signing cannot authorize the Data Protection Keychain access group.
  Add an Apple ID in Xcode > Settings > Accounts and use its Apple Development identity."
fi
team_id=$(team_id_of_identity "$identity") || team_id=""
[[ "$team_id" =~ ^[A-Z0-9]{10}$ ]] ||
    die "could not derive a 10-character Team ID from the '$identity' certificate"
echo "install-mac-app: signing identity: $identity"
echo "install-mac-app: signing team: $team_id"

assert_destination_replaceable
previous_requirement=""
if [[ -e "$destination" ]]; then
    previous_requirement="$(designated_requirement "$destination")"
fi

mkdir -p "$daemon_state_dir"
[[ -d "$daemon_state_dir" && ! -L "$daemon_state_dir" ]] ||
    die "the daemon state path is not a regular directory: $daemon_state_dir"
chmod 700 "$daemon_state_dir"

mkdir -p "$build_dir"
signing_certificate="$build_dir/FreesideMac.selected-signer.cer"
identity_certificate "$identity" |
    openssl x509 -outform DER -out "$signing_certificate" 2>/dev/null ||
    die "could not encode the '$identity' signing certificate"
[[ -s "$signing_certificate" ]] ||
    die "the '$identity' signing certificate is empty"

build_commit=$(git -C "$repo_root" rev-parse HEAD) ||
    die "could not read the commit of the checkout at $repo_root"
checkout_status=$(git -C "$repo_root" status --porcelain) ||
    die "could not read the status of the checkout at $repo_root"
[[ -z "$checkout_status" ]] || build_commit+="-dirty"
echo "install-mac-app: building commit $build_commit"

if [[ "$daemon_path_given" == false ]]; then
    daemon_build=$(git -C "$repo_root" log -1 --no-show-signature --format=%H HEAD -- daemon) ||
        die "could not read the last daemon commit of the checkout at $repo_root"
    [[ -n "$daemon_build" ]] ||
        die "the checkout at $repo_root has no commit that changed daemon/"
    daemon_status=$(git -C "$repo_root" status --porcelain --untracked-files=all -- daemon) ||
        die "could not read the daemon status of the checkout at $repo_root"
    [[ -z "$daemon_status" ]] || daemon_build+="-dirty"
    echo "install-mac-app: daemon build $daemon_build"
    launcher_build=$(GOFLAGS='' GOWORK=off go run -C "$repo_root/daemon" ./cmd/freeside-launcher-build) ||
        die "could not compute the launcher build hash of $repo_root/daemon"
    [[ -n "$launcher_build" ]] ||
        die "the launcher build hash of $repo_root/daemon was empty"
    echo "install-mac-app: launcher build $launcher_build"
    daemon_path="$build_dir/freesided"
    daemon_build_log="$build_dir/go-build.log"
    echo "install-mac-app: building freesided (log: $daemon_build_log)"
    if ! GOFLAGS='' GOWORK=off go build -C "$repo_root/daemon" -trimpath -buildvcs=false \
        -ldflags "-X main.version=$daemon_build -X main.launcherBuild=$launcher_build" \
        -o "$daemon_path" ./cmd/freesided >"$daemon_build_log" 2>&1; then
        tail -40 "$daemon_build_log" >&2
        die "the freesided build failed; full log at $daemon_build_log"
    fi
fi
# The digest of the unsigned binary: signing changes the bytes, so only this
# one is comparable across installs.
new_daemon_digest=$(shasum -a 256 "$daemon_path" | awk '{ print $1 }') ||
    die "could not compute the sha256 of $daemon_path"

build_log="$build_dir/xcodebuild.log"
echo "install-mac-app: building Release (log: $build_log)"
if ! xcodebuild \
    -project "$app_dir/Freeside.xcodeproj" \
    -scheme FreesideMac \
    -configuration Release \
    -destination 'platform=macOS' \
    -skipPackagePluginValidation \
    -derivedDataPath "$build_dir" \
    -allowProvisioningUpdates \
    CODE_SIGN_STYLE=Automatic \
    CODE_SIGN_IDENTITY="Apple Development" \
    DEVELOPMENT_TEAM="$team_id" \
    FREESIDE_MAC_BUNDLE_ID="$bundle_id" \
    FREESIDE_MAC_APP_ICON_NAME="$app_icon_name" \
    build >"$build_log" 2>&1; then
    tail -40 "$build_log" >&2
    die "build failed; full log at $build_log"
fi

built_app="$build_dir/Build/Products/Release/FreesideMac.app"
[[ -d "$built_app" ]] || die "build produced no app at $built_app"
preserved_entitlements="$build_dir/FreesideMac.xcode.entitlements"
verify_provisioned_app "$built_app" "$preserved_entitlements"
# The tier the app resolves at launch, and the names Finder, the Dock, and
# the menu bar show. The provisioning profile binds none of them, and the
# re-sign below seals them all. The Release build already reads "Freeside"
# (FREESIDE_MAC_DISPLAY_NAME), but the tier table still fixes the installed
# names, and dev overrides them. The icon and the Debug build's names are
# build settings instead, the icon checked here, because the Debug build has
# no installer step to patch them.
built_info="$built_app/Contents/Info.plist"
plutil -replace CFBundleDisplayName -string "$display_name" "$built_info" ||
    die "could not set the app display name"
plutil -replace CFBundleName -string "$bundle_name" "$built_info" ||
    die "could not set the app bundle name"
plutil -replace FreesideEnvironment -string "$target" "$built_info" ||
    die "could not set the app environment"
plutil -replace FreesideBuildCommit -string "$build_commit" "$built_info" ||
    die "could not record the build commit"
plutil -replace FreesideDaemonDigest -string "$new_daemon_digest" "$built_info" ||
    die "could not record the daemon digest"
if [[ "$daemon_path_given" == false ]]; then
    plutil -replace FreesideDaemonBuild -string "$daemon_build" "$built_info" ||
        die "could not record the daemon build name"
    require_plist_value "$built_info" FreesideDaemonBuild "$daemon_build" "the daemon build name"
    plutil -replace FreesideLauncherBuild -string "$launcher_build" "$built_info" ||
        die "could not record the launcher build hash"
    require_plist_value "$built_info" FreesideLauncherBuild "$launcher_build" "the launcher build hash"
fi
require_plist_value "$built_info" CFBundleDisplayName "$display_name" "the app display name"
require_plist_value "$built_info" CFBundleName "$bundle_name" "the app bundle name"
require_plist_value "$built_info" CFBundleIconName "$app_icon_name" "the app icon name"
require_plist_value "$built_info" FreesideEnvironment "$target" "the app environment"
require_plist_value "$built_info" FreesideBuildCommit "$build_commit" "the build commit"
require_plist_value "$built_info" FreesideDaemonDigest "$new_daemon_digest" "the daemon digest"
# The app registers the plist its FreesideEnvironment names, so a dev bundle
# ships its own file and label rather than a second ai.freeside.daemon.
launch_agent_dir="$built_app/Contents/Library/LaunchAgents"
launch_agent_plist="$launch_agent_dir/$daemon_label.plist"
[[ -f "$launch_agent_dir/ai.freeside.daemon.plist" ]] ||
    die "the built app contains no bundled LaunchAgent at $launch_agent_dir/ai.freeside.daemon.plist"
if [[ "$launch_agent_dir/ai.freeside.daemon.plist" != "$launch_agent_plist" ]]; then
    mv "$launch_agent_dir/ai.freeside.daemon.plist" "$launch_agent_plist" ||
        die "could not rename the bundled LaunchAgent for $daemon_label"
fi
plutil -replace Label -string "$daemon_label" "$launch_agent_plist" ||
    die "could not bind the LaunchAgent label"
require_plist_value "$launch_agent_plist" Label "$daemon_label" "the LaunchAgent label"
select_new_app "$built_app" "$new_daemon_digest" "$build_dir/drain.stderr"
mkdir -p "$(dirname "$bundled_daemon")"
ditto "$daemon_path" "$bundled_daemon" ||
    die "could not copy freesided into the app bundle"
chmod 755 "$bundled_daemon"
[[ -f "$bundled_daemon" && -x "$bundled_daemon" ]] ||
    die "the bundled freesided executable is missing or not executable"
# `plutil -replace ProgramArguments.<N>` inserts at the index instead of
# overwriting it, shifting each placeholder down rather than replacing it, so
# per-index replacement shipped a doubled arg vector with the template tokens
# still present (#762). Rewrite the whole array in one position-independent
# call; the arg structure now mirrors the bundled plist template, and the
# guard below re-reads and verifies it. The dynamic state paths are
# JSON-encoded (json_string) before they enter the fragment so a backslash or
# double quote in the pathname binds literally instead of being decoded or
# injecting arguments; see json_string for why a raw interpolation does not
# fail closed on those bytes.
plutil -replace ProgramArguments -json \
    "[\"freesided\",\"-environment\",\"$target\",\"-db\",\"$(json_string "$db_path")\",\"-state-dir\",\"$(json_string "$daemon_state_dir")\",\"-listen\",\"$(json_string "$listen_addr")\"]" \
    "$launch_agent_plist" || die "could not bind the daemon program arguments"
plutil -replace StandardErrorPath -string "$stderr_path" \
    "$launch_agent_plist" || die "could not bind the daemon stderr log path"

# Re-read the templated values and require them to equal exactly what was just
# written, not merely that no "__FREESIDE_" prefix survived: an operator's
# legal home path can itself contain that substring (e.g. /Users/__FREESIDE_x),
# so a prefix check would abort a correct install. Extract each argument in raw
# form and compare byte-for-byte: `raw` yields the unescaped scalar, so any
# metacharacter in the path (a backslash, an XML `&`/`<`/`>`, a double quote)
# compares literally, where an xml1/json re-extraction would re-encode it and
# spuriously mismatch. The entry past the last expected index must be absent,
# so a doubled vector (the #762 defect) is caught, not just per-element drift.
# Fails closed on every real install (#762).
expected_args=(freesided -environment "$target" -db "$db_path" -state-dir "$daemon_state_dir" -listen "$listen_addr")
for i in "${!expected_args[@]}"; do
    got=$(plutil -extract "ProgramArguments.$i" raw -o - "$launch_agent_plist") ||
        die "the templated daemon program arguments are shorter than expected (see #762)"
    [[ "$got" == "${expected_args[$i]}" ]] ||
        die "templated daemon argument $i does not match the expected value (see #762)"
done
if plutil -extract "ProgramArguments.${#expected_args[@]}" raw -o - "$launch_agent_plist" \
    >/dev/null 2>&1; then
    die "the templated daemon program arguments have more entries than expected (see #762)"
fi
templated_path=$(plutil -extract EnvironmentVariables.PATH raw -o - "$launch_agent_plist") ||
    die "could not read the daemon's PATH from the LaunchAgent"
[[ "$templated_path" == "$daemon_path_env" ]] ||
    die "the LaunchAgent's PATH does not match the one the daemon needs: $templated_path"
templated_stderr=$(plutil -extract StandardErrorPath raw -o - "$launch_agent_plist") ||
    die "could not read the templated daemon stderr log path"
[[ "$templated_stderr" == "$stderr_path" ]] ||
    die "the templated daemon stderr path does not match the expected value (see #762)"

# Templating changes the outer bundle seal produced by Xcode. Re-sign only
# after every host-local path is final, explicitly reusing Xcode's provisioned
# entitlements. The helper gets the same identity first so Service Management
# can validate it, then the outer seal binds that exact executable before the
# artifact can replace the installed app.
codesign --force --sign "$identity" "$bundled_daemon" ||
    die "the bundled freesided executable could not be signed"
codesign --verify --strict "$bundled_daemon" ||
    die "the bundled freesided executable failed signature verification"

if installed_daemon_matches_new && registration_is_current; then
    daemon_unchanged=true
fi
if [[ "$daemon_unchanged" == true ]]; then
    echo "install-mac-app: freesided is unchanged; leaving the daemon and its registration as they are"
    ditto "$installed_daemon" "$bundled_daemon" ||
        die "could not copy the installed freesided into the app bundle"
    cmp -s "$installed_daemon" "$bundled_daemon" ||
        die "the bundled freesided differs from the installed one it was copied from"
    codesign --verify --strict "$bundled_daemon" ||
        die "the installed freesided failed signature verification"
else
    echo "install-mac-app: freesided changed; the daemon restarts on the new build"
fi

codesign --force --sign "$identity" --entitlements "$preserved_entitlements" "$built_app" ||
    die "the templated app could not be signed"
final_entitlements="$build_dir/FreesideMac.final.entitlements"
verify_provisioned_app "$built_app" "$final_entitlements"

check_new_daemon_database

if [[ "$daemon_unchanged" == true ]]; then
    [[ "$force_drain" == false ]] ||
        echo "install-mac-app: --force has nothing to do: the daemon is unchanged and keeps running"
else
    drain_running_daemon "$build_commit" "$force_drain"
fi

quit_running_app
checkpoint_update
replace_installed_app

new_requirement="$(designated_requirement "$destination")"
if [[ "$server_url_given" == true ]]; then
    defaults write "$bundle_id" FreesideServerURL -string "$server_url"
    echo "install-mac-app: daemon URL set to $server_url"
fi

echo "install-mac-app: installed $destination"
echo "install-mac-app: designated requirement: ${new_requirement:-unknown}"
if [[ -n "$previous_requirement" && "$previous_requirement" != "$new_requirement" ]]; then
    echo "install-mac-app: WARNING: the designated requirement changed since the" >&2
    echo "  previous install, so the Keychain no longer recognizes this app and" >&2
    echo "  the device must be re-paired. Previous: $previous_requirement" >&2
fi

finish_update "$launch_after_install" true
