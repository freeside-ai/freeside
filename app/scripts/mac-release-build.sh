# mac-release-build.sh — install-mac-app.sh --release-build: build the two
# signed programs of one Freeside release (issue #2939).
#
# Usage: install-mac-app.sh --release-build
#          --channel stable|main      stable needs a clean checkout of the tag
#                                     v<version>; main a commit on origin/main
#          --version X.Y.Z            CFBundleShortVersionString
#          --sequence N               CFBundleVersion, one rising number across
#                                     both channels
#          --team TEAMID              the publisher's Apple team
#          --identity SHA1            the Developer ID Application certificate
#          --profile PATH             the app's Developer ID provisioning profile
#          --feed-url URL             the https feed installed copies read
#          --public-key BASE64        the Ed25519 key that signs the feed
#          --output DIR               a new directory for the results
#          [--previous-app PATH]      the last published Freeside.app
#
# It writes files only: it reads no installed app, registration, preference,
# or database, and it neither notarizes nor publishes. scripts/mac-release.py
# does the first; a person does the second.
#
# The output directory holds Freeside.app, freesided (the host launcher), and
# release.json (their shared identity). The app's daemon carries no per-release
# data, so when its unsigned digest equals the previous release's, that
# release's signed bytes are sealed in unchanged and an update leaves the
# running daemon alone. The host launcher is a separate build of the same
# sources with an Info.plist in its __TEXT,__info_plist section, which its
# signature seals and a reader can extract without running it:
#
#   CFBundleIdentifier          ai.freeside.launcher (its code identifier too)
#   CFBundleVersion             the release sequence, a decimal integer
#   CFBundleShortVersionString  the release version
#   FreesideLauncherBuild       main.launcherBuild, as sha256:<hex>
#   FreesideBuildCommit         the release commit
#
# Environment:
#   FREESIDE_MAC_BUILD_DIR    derived data (default: app/DerivedData/mac-release)
# shellcheck shell=bash disable=SC2034,SC2154 # shared with install-mac-app.sh
readonly launcher_bundle_id=ai.freeside.launcher
readonly app_daemon_id=ai.freeside.freesided

release_build() {
    local channel="" version="" sequence="" team="" identity="" profile="" feed_url="" public_key="" output="" previous_app=""
    while [[ $# -gt 0 ]]; do
        [[ $# -ge 2 && -n "$2" ]] || die "--release-build: $1 needs a value"
        case "$1" in
        --channel) channel=$2 ;;
        --version) version=$2 ;;
        --sequence) sequence=$2 ;;
        --team) team=$2 ;;
        --identity) identity=$2 ;;
        --profile) profile=$2 ;;
        --feed-url) feed_url=$2 ;;
        --public-key) public_key=$2 ;;
        --output) output=$2 ;;
        --previous-app) previous_app=$2 ;;
        *) die "--release-build doesn't take $1" ;;
        esac
        shift 2
    done
    [[ "$channel" == stable || "$channel" == main ]] || die "--channel must be stable or main"
    [[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || die "--version must be X.Y.Z: $version"
    [[ "$sequence" =~ ^[1-9][0-9]{0,17}$ ]] || die "--sequence must be a positive integer: $sequence"
    [[ "$team" =~ ^[A-Z0-9]{10}$ ]] || die "--team must be a 10-character Team ID"
    [[ "$identity" =~ ^[0-9A-Fa-f]{40}$ ]] || die "--identity must be a certificate's SHA-1 fingerprint"
    [[ -f "$profile" ]] || die "--profile is not a file: $profile"
    [[ "$feed_url" =~ ^https://[A-Za-z0-9.-]+/[^[:space:]#]+$ ]] || die "--feed-url must be an https URL with no port or login: $feed_url"
    [[ "$public_key" =~ ^[A-Za-z0-9+/]{43}=$ ]] || die "--public-key must be a base64 Ed25519 public key"
    [[ "$output" == /* ]] || die "--output must be absolute"
    [[ ! -e "$output" && ! -L "$output" ]] || die "--output already exists: $output"
    [[ -z "$previous_app" || -d "$previous_app" ]] || die "--previous-app is not an app: $previous_app"

    target=prod
    bundle_id=ai.freeside.app.macos
    display_name=Freeside
    bundle_name=Freeside
    app_icon_name=AppIcon
    team_id=$team
    build_dir="${FREESIDE_MAC_BUILD_DIR:-$app_dir/DerivedData/mac-release}"
    [[ "$build_dir" =~ ^/[^[:space:],\'\"]+$ ]] || die "the release build directory can't contain spaces, commas, or quotes: $build_dir"
    mkdir -p "$build_dir"

    read_build_commit
    [[ "$build_commit" != *-dirty ]] || die "a release needs a clean checkout"
    require_release_revision "$channel" "$version"
    write_signing_certificate "$identity"
    require_developer_id_certificate "$identity"
    release_entitlements="$build_dir/FreesideMac.release.entitlements"
    write_release_entitlements "$profile"

    read_daemon_build
    [[ "$daemon_build" != *-dirty && "$launcher_build" =~ ^sha256:[0-9a-f]{64}$ ]] ||
        die "a release needs a stamped daemon and launcher"
    local daemon="$build_dir/freesided" launcher="$build_dir/launcher/freesided"
    build_freesided "$daemon"
    new_daemon_digest=$(shasum -a 256 "$daemon" | awk '{ print $1 }')
    mkdir -p "$build_dir/launcher"
    write_launcher_metadata "$build_dir/launcher/Info.plist" "$sequence" "$version"
    build_freesided "$launcher" \
        "-linkmode=external '-extldflags=-sectcreate __TEXT __info_plist $build_dir/launcher/Info.plist'"

    build_release_app "$version" "$sequence"
    local app="$build_dir/Build/Products/Release/FreesideMac.app"
    [[ -d "$app" ]] || die "build produced no app at $app"
    record_build_identity "$app/Contents/Info.plist"
    record_release_identity "$app/Contents/Info.plist" "$channel" "$version" "$sequence" "$feed_url" "$public_key"
    add_release_contents "$app" "$daemon" "$profile"
    sign_release_app "$app" "$identity" "$previous_app"
    sign_launcher "$launcher" "$identity" "$sequence"

    mkdir "$output"
    ditto "$app" "$output/Freeside.app"
    ditto "$launcher" "$output/freesided"
    jq -n --arg channel "$channel" --arg version "$version" --argjson sequence "$sequence" \
        --arg team "$team" --arg bundle_identifier "$bundle_id" --arg commit "$build_commit" \
        --arg daemon_build "$daemon_build" --arg daemon_digest "$new_daemon_digest" \
        --arg launcher_build "$launcher_build" --arg feed_url "$feed_url" --arg public_key "$public_key" \
        --arg minimum_system "$(plist_value "$app/Contents/Info.plist" LSMinimumSystemVersion)" \
        --argjson daemon_reused "$daemon_reused" '$ARGS.named' >"$output/release.json"
    echo "install-mac-app: release $sequence ($version, $channel) built in $output"
}

require_release_revision() {
    local channel=$1 version=$2
    if [[ "$channel" == stable ]]; then
        grep -Fxq "v$version" <<<"$(git -C "$repo_root" tag --points-at HEAD)" ||
            die "a stable release needs HEAD to be the tag v$version"
        return
    fi
    git -C "$repo_root" merge-base --is-ancestor HEAD refs/remotes/origin/main ||
        die "a main release needs a commit that is on origin/main"
}

require_developer_id_certificate() {
    local text
    text=$(openssl x509 -inform DER -in "$signing_certificate" -noout -text -nameopt multiline)
    grep -q '1\.2\.840\.113635\.100\.6\.1\.13' <<<"$text" ||
        die "--identity is not a Developer ID Application certificate"
    [[ "$(team_id_of_identity "$1")" == "$team_id" ]] ||
        die "--identity doesn't belong to team $team_id"
}

write_release_entitlements() {
    local profile=$1 profile_plist="$build_dir/FreesideMac.release-profile.plist" prefix expires
    security cms -D -i "$profile" >"$profile_plist" 2>/dev/null || die "could not decode --profile"
    [[ "$(plist_value "$profile_plist" ProvisionsAllDevices)" == true ]] ||
        die "--profile isn't a Developer ID distribution profile"
    expires=$(plist_value "$profile_plist" ExpirationDate) || die "--profile has no expiration date"
    [[ "$expires" > "$(date -u +%Y-%m-%dT%H:%M:%SZ)" ]] || die "--profile expired on $expires"
    require_profile_signer "$profile_plist"
    prefix=$(plist_value "$profile_plist" ApplicationIdentifierPrefix.0) || die "--profile has no application-identifier prefix"
    [[ "$prefix" =~ ^[A-Z0-9]{10}$ ]] || die "--profile has a malformed application-identifier prefix"
    sed "s/\$(AppIdentifierPrefix)\$(PRODUCT_BUNDLE_IDENTIFIER)/$prefix.$bundle_id/" \
        "$app_dir/Apps/macOS/FreesideMac.entitlements" >"$release_entitlements"
    ! grep -Fq "\$(" "$release_entitlements" || die "FreesideMac.entitlements has a setting a release can't expand"
    plutil -insert 'com\.apple\.application-identifier' -string "$prefix.$bundle_id" "$release_entitlements"
    plutil -insert 'com\.apple\.developer\.team-identifier' -string "$team_id" "$release_entitlements"
}

write_launcher_metadata() {
    local plist=$1 pair
    rm -f "$plist"
    plutil -create xml1 "$plist"
    for pair in CFBundleInfoDictionaryVersion=6.0 CFBundleIdentifier="$launcher_bundle_id" CFBundleName=freesided \
        CFBundleVersion="$2" CFBundleShortVersionString="$3" FreesideLauncherBuild="$launcher_build" \
        FreesideBuildCommit="$build_commit"; do
        plutil -insert "${pair%%=*}" -string "${pair#*=}" "$plist"
    done
}

build_release_app() {
    local build_log="$build_dir/xcodebuild.log"
    echo "install-mac-app: building the release app (log: $build_log)"
    if ! xcodebuild -project "$app_dir/Freeside.xcodeproj" -scheme FreesideMac -configuration Release \
        -destination 'generic/platform=macOS' -skipPackagePluginValidation \
        -onlyUsePackageVersionsFromResolvedFile -derivedDataPath "$build_dir" \
        ARCHS=arm64 ONLY_ACTIVE_ARCH=NO CODE_SIGNING_ALLOWED=NO \
        MARKETING_VERSION="$1" CURRENT_PROJECT_VERSION="$2" \
        FREESIDE_MAC_BUNDLE_ID="$bundle_id" FREESIDE_MAC_APP_ICON_NAME="$app_icon_name" \
        clean build >"$build_log" 2>&1; then
        tail -40 "$build_log" >&2
        die "the release app build failed; full log at $build_log"
    fi
}

record_release_identity() {
    local info=$1 pair key
    for pair in FreesideReleaseTeam="$team_id" FreesideReleaseChannel="$2" SUFeedURL="$5" SUPublicEDKey="$6"; do
        plutil -replace "${pair%%=*}" -string "${pair#*=}" "$info"
    done
    for key in SURequireSignedFeed SUVerifyUpdateBeforeExtraction; do
        plutil -replace "$key" -bool true "$info"
    done
    for key in SUEnableAutomaticChecks SUAutomaticallyUpdate SUAllowsAutomaticUpdates; do
        plutil -replace "$key" -bool false "$info"
    done
    plutil -replace SUSignedFeedFailureExpirationInterval -integer 0 "$info"
    require_plist_value "$info" CFBundleIdentifier "$bundle_id" "the app's bundle identifier"
    require_plist_value "$info" CFBundleShortVersionString "$3" "the release version"
    require_plist_value "$info" CFBundleVersion "$4" "the release sequence"
}

add_release_contents() {
    local app=$1 resources="$1/Contents/Resources"
    ditto "$app_dir/Apps/macOS/LaunchAgents/release/ai.freeside.daemon.plist" \
        "$app/Contents/Library/LaunchAgents/ai.freeside.daemon.plist"
    mkdir -p "$resources"
    ditto "$2" "$resources/freesided"
    ditto "$app_dir/scripts/freeside-update.sh" "$resources/freeside-update"
    ditto "$app_dir/scripts/mac-update-transaction.sh" "$resources/mac-update-transaction.sh"
    chmod 755 "$resources/freesided" "$resources/freeside-update"
    ditto "$3" "$app/Contents/embedded.provisionprofile"
}

developer_id_codesign() {
    codesign --force --sign "$signing_identity" --options runtime --timestamp "$@" ||
        die "could not sign ${*: -1}"
}

sign_release_app() {
    local app=$1 previous_app=$3 sparkle="$1/Contents/Frameworks/Sparkle.framework" nested binary
    signing_identity=$2
    for nested in XPCServices/Installer.xpc XPCServices/Downloader.xpc Autoupdate Updater.app; do
        [[ -e "$sparkle/Versions/B/$nested" ]] || die "Sparkle.framework has no $nested; check the pinned version's layout"
        developer_id_codesign --preserve-metadata=entitlements "$sparkle/Versions/B/$nested"
    done
    developer_id_codesign "$sparkle"
    seal_daemon "$app/Contents/Resources/freesided" "$previous_app"
    developer_id_codesign --entitlements "$release_entitlements" "$app"
    codesign --verify --deep --strict "$app" || die "the release app failed signature verification"
    verify_provisioned_app "$app" "$build_dir/FreesideMac.final.entitlements"
    while IFS= read -r -d '' binary; do
        ! lipo -archs "$binary" >/dev/null 2>&1 || require_distribution_signature "$binary"
    done < <(find "$app/Contents" -type f -print0)
}

seal_daemon() {
    local daemon=$1 previous_app=$2
    daemon_reused=false
    if [[ -n "$previous_app" ]]; then
        codesign --verify --deep --strict -R="$(developer_id_requirement "$bundle_id" "$team_id")" "$previous_app" ||
            die "--previous-app isn't a release signed by team $team_id"
        codesign --verify --strict -R="$(developer_id_requirement "$app_daemon_id" "$team_id")" \
            "$previous_app/Contents/Resources/freesided" || die "--previous-app's daemon isn't signed by team $team_id"
        if [[ "$(plist_value "$previous_app/Contents/Info.plist" FreesideDaemonDigest)" == "$new_daemon_digest" ]]; then
            ditto "$previous_app/Contents/Resources/freesided" "$daemon"
            cmp -s "$previous_app/Contents/Resources/freesided" "$daemon" || die "could not reuse the previous signed daemon"
            daemon_reused=true
            echo "install-mac-app: the daemon is unchanged; reusing the previous release's signed bytes"
            return
        fi
    fi
    developer_id_codesign --identifier "$app_daemon_id" "$daemon"
}

require_distribution_signature() {
    local display
    display=$(codesign --display --verbose=2 "$1" 2>&1) || die "$1 isn't signed"
    grep -Fxq "TeamIdentifier=$team_id" <<<"$display" || die "$1 isn't signed by team $team_id"
    grep -Eq '^CodeDirectory .*flags=0x[0-9a-f]+\([^)]*runtime' <<<"$display" || die "$1 lacks the hardened runtime"
    grep -q '^Timestamp=' <<<"$display" || die "$1 has no secure timestamp"
}

sign_launcher() {
    local launcher=$1 sealed="$build_dir/launcher/sealed.plist"
    signing_identity=$2
    [[ "$(lipo -archs "$launcher")" == arm64 ]] || die "the host launcher isn't an Apple silicon build"
    developer_id_codesign --identifier "$launcher_bundle_id" "$launcher"
    codesign --verify --strict -R="$(developer_id_requirement "$launcher_bundle_id" "$team_id")" "$launcher" ||
        die "the host launcher failed signature verification"
    require_distribution_signature "$launcher"
    segedit "$launcher" -extract __TEXT __info_plist "$sealed" || die "the host launcher has no sealed metadata"
    require_plist_value "$sealed" CFBundleVersion "$3" "the host launcher's sequence"
    require_plist_value "$sealed" FreesideLauncherBuild "$launcher_build" "the host launcher's build"
    [[ "$(strings -a "$launcher" | grep -Fc "$launcher_build")" -ge 2 ]] ||
        die "the host launcher's own stamp doesn't match its metadata"
}
