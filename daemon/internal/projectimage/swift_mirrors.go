package projectimage

const (
	swiftMirrorDiscoveryPath = "/opt/freeside/project-toolchain/discover-swift-mirrors"
	swiftMirrorBakePath      = "/opt/freeside/project-toolchain/bake-swift-mirrors"
	swiftMirrorURLsPath      = "/opt/freeside/project-toolchain/swift-mirror-urls"
	swiftMirrorListMount     = "/tmp/freeside-swift-mirror-urls"
	swiftMirrorRecordPath    = SwiftMirrorsPath + "/urls"
)

const swiftMirrorDiscovery = `#!/usr/bin/busybox sh
set -eu
seed=/opt/freeside/project-seed
work=$(/usr/bin/busybox mktemp -d /tmp/freeside-swift-discovery.XXXXXX)
trap '/usr/bin/busybox rm -rf "$work"' EXIT

fresh_package() {
	/usr/bin/busybox rm -rf "$work/package" "$work/home"
	/usr/bin/busybox mkdir "$work/package" "$work/home"
	/usr/bin/busybox cp "$seed/Package.swift" "$seed/Package.resolved" "$work/package/"
}

fresh_package
HOME=$work/home swift package dump-package --package-path "$work/package" >"$work/manifest.json"
if ! jq -e '[.dependencies[] | select(has("fileSystem"))] | length == 0' \
	"$work/manifest.json" >/dev/null; then
	echo "Package.swift declares a local path dependency, which no project image serves" >&2
	exit 1
fi

HOME=$work/home swift package resolve --package-path "$work/package" \
	--only-use-versions-from-resolved-file
{
	for repository in "$work/package/.build/repositories/"*; do
		[ -d "$repository" ] || continue
		git -C "$repository" config --get remote.origin.url
	done
	for checkout in "$work/package/.build/checkouts/"*; do
		[ -d "$checkout" ] || continue
		git -C "$checkout" submodule foreach --quiet --recursive \
			'git config --get remote.origin.url'
	done
} | /usr/bin/busybox sort -u >/opt/freeside/project-toolchain/swift-mirror-urls
/usr/bin/busybox sh /opt/freeside/project-toolchain/bake-swift-mirrors \
	/opt/freeside/project-toolchain/swift-mirror-urls

fresh_package
closed=http://127.0.0.1:9
HOME=$work/home HTTP_PROXY=$closed HTTPS_PROXY=$closed http_proxy=$closed https_proxy=$closed \
	ALL_PROXY=$closed all_proxy=$closed \
	swift package resolve --package-path "$work/package" --only-use-versions-from-resolved-file
if ! /usr/bin/busybox cmp -s "$work/package/Package.resolved" "$seed/Package.resolved"; then
	echo "the baked mirrors resolve Package.resolved differently" >&2
	exit 1
fi
`

const swiftMirrorBake = `#!/usr/bin/busybox sh
set -eu
list=$1
mirrors=/opt/freeside/swiftpm-mirrors
low_speed_limit=1000
low_speed_time=60
retry_pause=5
if [ ! -f "$list" ] || [ -L "$list" ]; then
	echo "the Swift mirror URL list is not a regular file" >&2
	exit 1
fi
mirror_clone() {
	git -c http.lowSpeedLimit="$low_speed_limit" -c http.lowSpeedTime="$low_speed_time" \
		clone --quiet --mirror -- "$1" "$2"
}
/usr/bin/busybox mkdir "$mirrors"
git config --file "$mirrors/gitconfig" protocol.file.allow always
while IFS= read -r url; do
	case "$url" in
	https://*) ;;
	*)
		echo "Swift dependency $url is not an https URL" >&2
		exit 1
		;;
	esac
	if printf '%s' "$url" | /usr/bin/busybox grep -q '[^!-~]'; then
		echo "Swift dependency URL holds a space or control character" >&2
		exit 1
	fi
	printf '%s\n' "$url" >>"$mirrors/urls"
	key=${url%.git}
	name=$(printf '%s' "$key" | /usr/bin/busybox sha256sum | /usr/bin/busybox cut -c1-64).git
	if [ ! -d "$mirrors/$name" ]; then
		echo "mirroring $url"
		mirror_clone "$url" "$mirrors/$name" || {
			/usr/bin/busybox sleep "$retry_pause"
			echo "retrying $url"
			mirror_clone "$url" "$mirrors/$name"
		} || {
			echo "Swift dependency mirror $url failed after 2 attempts" >&2
			exit 1
		}
		git config --file "$mirrors/gitconfig" --add "url.file://$mirrors/$name.insteadOf" "$key"
		git config --file "$mirrors/gitconfig" --add "url.file://$mirrors/$name.insteadOf" "$key.git"
	fi
done <"$list"
`
