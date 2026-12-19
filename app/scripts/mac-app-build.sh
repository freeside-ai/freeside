# mac-app-build.sh — the build and signature checks every Mac build of
# Freeside shares: install-mac-app.sh sources it for a source install and for
# a release build (mac-release-build.sh). It reads the checkout and writes only
# under build_dir.
#
# The caller defines die and plist_value and sets repo_root, build_dir,
# bundle_id, team_id, display_name, bundle_name, app_icon_name, and target.
# shellcheck shell=bash disable=SC2154 # the caller sets these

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

write_signing_certificate() {
    local identity=$1
    signing_certificate="$build_dir/FreesideMac.selected-signer.cer"
    identity_certificate "$identity" |
        openssl x509 -outform DER -out "$signing_certificate" 2>/dev/null ||
        die "could not encode the '$identity' signing certificate"
    [[ -s "$signing_certificate" ]] ||
        die "the '$identity' signing certificate is empty"
}

read_build_commit() {
    local checkout_status
    build_commit=$(git -C "$repo_root" rev-parse HEAD) ||
        die "could not read the commit of the checkout at $repo_root"
    checkout_status=$(git -C "$repo_root" status --porcelain) ||
        die "could not read the status of the checkout at $repo_root"
    [[ -z "$checkout_status" ]] || build_commit+="-dirty"
    echo "install-mac-app: building commit $build_commit"
}

read_daemon_build() {
    local daemon_status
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
}

build_freesided() {
    local output=$1 linker_flags=${2:-} daemon_build_log
    daemon_build_log="$build_dir/$(basename "$output").go-build.log"
    echo "install-mac-app: building freesided (log: $daemon_build_log)"
    if ! GOFLAGS='' GOWORK=off go build -C "$repo_root/daemon" -trimpath -buildvcs=false \
        -ldflags "-X main.version=$daemon_build -X main.launcherBuild=$launcher_build${linker_flags:+ $linker_flags}" \
        -o "$output" ./cmd/freesided >"$daemon_build_log" 2>&1; then
        tail -40 "$daemon_build_log" >&2
        die "the freesided build failed; full log at $daemon_build_log"
    fi
}

record_build_identity() {
    local built_info=$1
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
    if [[ -n "${daemon_build:-}" ]]; then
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
}
