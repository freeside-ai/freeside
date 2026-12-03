#!/usr/bin/env bash
# Check the Antigravity review image (issue #3944).
#
# A sibling of scripts/check-agent-image.sh, which it runs first: an image
# that fails ward's allowlist fails here too. It then checks, inside the image,
# what images/agent-agy/README.md says the image is:
#
#   1. The binary at /usr/local/bin/agy has the sha256 the Containerfile pins,
#      and `agy --version` reports the pinned version.
#   2. No D-Bus daemon or keyring provider is on PATH or installed, so the CLI
#      keeps its sign-in in its file store under $HOME (spike item 2).
#   3. No update host is asked for at start. The CLI runs, signed out, on an
#      internal network whose only route is scripts/agy-probe-proxy.py: a
#      proxy on the host that records each request's authority and refuses
#      it. A control request (`git ls-remote` to example.com) runs first and
#      must be recorded, so a probe that records nothing can't pass. The check
#      fails when any recorded host starts with `auto-updater`, and prints
#      every recorded authority. Signed out, this shows what the CLI asks for
#      at start; it needs no sign-in and holds no credential. It does not
#      prove AGY_CLI_DISABLE_AUTO_UPDATE works: signed out, the spike saw no
#      update request even with it empty (item 1). Nor does it require a
#      request from agy, so an agy that ignored the proxy variables would be
#      recorded asking for nothing; the printed list shows which happened.
#
# Every guest runs with the variables each daemon launch sets:
# AGY_CLI_DISABLE_AUTO_UPDATE=true and a throwaway HOME. Steps 1 and 2 run
# with networking off.
#
# Exit 0 means every check passed; 1 means one failed or cleanup failed; 2 is
# a usage error.
#
# Usage:
#   scripts/check-agy-image.sh <image-reference> [container-executable]
#
# Needs jq and python3 on the host. The pins are read from
# images/agent-agy/Containerfile.
#
# Cleanup: the check creates one internal network and names every guest it
# starts, each labelled with an unguessable token. On every exit, interrupts
# included, it stops the proxy it started (by the PID it recorded), then
# deletes each guest and the network it named, and each only after an inspect
# shows this run's token on it. A name that inspects as not found is already
# gone (guests run with --rm). It deletes nothing else.
#
# Bounds: each command inside a guest runs under the guest's own `timeout`.
# A wedged host runtime (a `container` call that never returns) is not bounded
# here; interrupt the check, and cleanup still runs.
#
# Environment overrides, set only by scripts/test-check-agy-image.sh to put
# stand-ins in place:
#   FREESIDE_CHECK_AGY_IMAGE_AGENT_CHECK  path of the allowlist check
#                                         (default: scripts/check-agent-image.sh)
#   FREESIDE_CHECK_AGY_IMAGE_PROXY        path of the probe proxy, run with
#                                         `python3 -I`
#                                         (default: scripts/agy-probe-proxy.py)
set -euo pipefail

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ] || [ -z "${1:-}" ] || [ -z "${2-container}" ]; then
	echo "check-agy-image: usage: scripts/check-agy-image.sh <image-reference> [container-executable]" >&2
	exit 2
fi
case "$1" in
-h | --help)
	awk 'NR == 1 { next } /^#/ { sub(/^# ?/, ""); print; next } { exit }' "$0"
	exit 0
	;;
esac
image_ref="$1"
container_bin="${2:-container}"

repo_root=$(cd "$(dirname "$0")/.." && pwd)
agent_check=${FREESIDE_CHECK_AGY_IMAGE_AGENT_CHECK:-$repo_root/scripts/check-agent-image.sh}
probe_proxy=${FREESIDE_CHECK_AGY_IMAGE_PROXY:-$repo_root/scripts/agy-probe-proxy.py}
containerfile=$repo_root/images/agent-agy/Containerfile

for tool in jq python3; do
	command -v "$tool" >/dev/null 2>&1 || {
		echo "check-agy-image: $tool is required" >&2
		exit 1
	}
done

pin_version=$(sed -n 's/^ARG AGY_VERSION=\(.*\)$/\1/p' "$containerfile" | head -n 1)
pin_sha256=$(sed -n 's/^ARG AGY_BINARY_SHA256=\(.*\)$/\1/p' "$containerfile" | head -n 1)
if ! printf '%s' "$pin_version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' ||
	! printf '%s' "$pin_sha256" | grep -Eq '^[0-9a-f]{64}$'; then
	echo "check-agy-image: could not read the agy version and binary sha256 pins from ${containerfile}" >&2
	exit 1
fi

# The token gates every delete, so it must be unguessable: a predictable value
# would let a local process plant a container or network that passes the
# ownership check and steer the delete (as check-agent-image.sh's token).
ownership_label="ai.freeside.agy-image-check.owner"
ownership_token="checker-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
if [ "${#ownership_token}" -ne 40 ]; then
	echo "check-agy-image: could not generate an ownership token" >&2
	exit 1
fi
name_prefix="freeside-agy-check-$(date +%s)-$$"

work=""
child_pid=""
proxy_pid=""
guest_names=()
network_name=""

# owned_by_this_run <inspect-json-file> <name>: the one ownership predicate.
# Containers and networks both report their name as .id and their labels under
# .configuration.labels.
owned_by_this_run() {
	jq -e --arg name "$2" --arg key "$ownership_label" --arg token "$ownership_token" '
		length == 1
		and .[0].id == $name
		and .[0].configuration.labels[$key] == $token' <"$1" >/dev/null 2>&1
}

# delete_owned <kind> <name>: kind is "container" or "network". Returns 0 when
# the object is gone or was deleted, 1 when it could not be judged or deleted.
delete_owned() {
	local kind=$1 name=$2 inspect delete
	if [ "$kind" = network ]; then
		inspect=("$container_bin" network inspect "$name")
		delete=("$container_bin" network delete "$name")
	else
		inspect=("$container_bin" inspect "$name")
		delete=("$container_bin" delete --force "$name")
	fi
	if ! "${inspect[@]}" >"$work/cleanup.json" 2>"$work/cleanup.err"; then
		# Apple container 1.1.0 reports "Error: <kind> not found: <name>".
		if grep -qF "${kind} not found: ${name}" "$work/cleanup.err"; then
			return 0
		fi
		echo "check-agy-image: could not inspect ${kind} ${name} for cleanup" >&2
		return 1
	fi
	if ! owned_by_this_run "$work/cleanup.json" "$name"; then
		echo "check-agy-image: refusing to delete ${kind} ${name}: it does not carry this run's token" >&2
		return 1
	fi
	if ! "${delete[@]}" >/dev/null 2>&1; then
		echo "check-agy-image: could not delete ${kind} ${name}" >&2
		return 1
	fi
}

cleanup() {
	local status=$? failed=0 name
	trap - EXIT
	trap '' HUP INT TERM
	if [ -n "$child_pid" ]; then
		kill -TERM "$child_pid" 2>/dev/null || true
		wait "$child_pid" 2>/dev/null || true
	fi
	if [ -n "$proxy_pid" ]; then
		kill -TERM "$proxy_pid" 2>/dev/null || true
		wait "$proxy_pid" 2>/dev/null || true
	fi
	if [ -n "$work" ]; then
		for name in ${guest_names[@]+"${guest_names[@]}"}; do
			delete_owned container "$name" || failed=1
		done
		if [ -n "$network_name" ]; then
			delete_owned network "$network_name" || failed=1
		fi
		rm -rf -- "$work" || failed=1
	fi
	if [ "$failed" -ne 0 ] && [ "$status" -eq 0 ]; then
		status=1
	fi
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

work=$(mktemp -d "${TMPDIR:-/tmp}/freeside-agy-check.XXXXXX")

# run_child <command...>: runs a command in the background and waits for it,
# so an interrupt reaches the trap at once instead of after the command
# returns. Cleanup stops the child.
run_child() {
	local status=0
	"$@" &
	child_pid=$!
	wait "$child_pid" || status=$?
	child_pid=""
	return "$status"
}

# run_guest <role> <stdout-file> <run options and image command...>: one --rm
# guest under a name this run owns. The name is recorded before the run, so an
# interrupted run is still cleaned up.
run_guest() {
	local role=$1 out=$2
	local name="${name_prefix}-${role}"
	shift 2
	guest_names+=("$name")
	run_child "$container_bin" run --rm --progress none --name "$name" \
		--label "${ownership_label}=${ownership_token}" \
		--env AGY_CLI_DISABLE_AUTO_UPDATE=true --env HOME=/tmp/agy-home \
		"$@" >"$out" 2>"$work/${role}.err"
}

failures=0
fail() {
	echo "check-agy-image: $1" >&2
	failures=$((failures + 1))
}

echo "check-agy-image: running the ward allowlist check" >&2
if ! run_child bash "$agent_check" "$image_ref" "$container_bin"; then
	echo "check-agy-image: ${image_ref} fails scripts/check-agent-image.sh" >&2
	exit 1
fi

echo "check-agy-image: checking the binary's digest and version" >&2
if run_guest sha256 "$work/sha256.out" --network none "$image_ref" \
	sha256sum /usr/local/bin/agy; then
	observed_sha256=$(cut -d' ' -f1 <"$work/sha256.out")
	if [ "$observed_sha256" != "$pin_sha256" ]; then
		fail "/usr/local/bin/agy has sha256 '${observed_sha256}', not the pinned ${pin_sha256}"
	fi
else
	fail "could not read the sha256 of /usr/local/bin/agy"
fi
if run_guest version "$work/version.out" --network none "$image_ref" \
	agy --version; then
	# `agy --version` prints the bare version (measured on 1.5.22).
	reported=$(cat "$work/version.out")
	if [ "$reported" != "$pin_version" ]; then
		fail "agy reports version '${reported}', not the pinned ${pin_version}"
	fi
else
	fail "agy --version failed"
fi

echo "check-agy-image: checking for a D-Bus daemon or keyring provider" >&2
# Prints "found:" and the name of each one present; a clean image prints
# "found:" alone. dpkg-query's status field keeps a removed package whose
# configuration files remain from counting as installed.
read -r -d '' secret_service_probe <<'PROBE' || true
found=""
for cmd in dbus-daemon dbus-broker dbus-launch gnome-keyring-daemon; do
	if command -v "$cmd" >/dev/null 2>&1; then found="$found $cmd"; fi
done
for pkg in dbus dbus-daemon dbus-broker gnome-keyring libsecret-1-0; do
	if [ "$(dpkg-query -W -f='${db:Status-Status}' "$pkg" 2>/dev/null)" = installed ]; then
		found="$found $pkg"
	fi
done
echo "found:$found"
PROBE
if run_guest secret-service "$work/secret-service.out" --network none \
	"$image_ref" sh -c "$secret_service_probe"; then
	secret_service=$(cat "$work/secret-service.out")
	case "$secret_service" in
	found:) ;;
	found:*) fail "the image carries a D-Bus daemon or keyring provider:${secret_service#found:}" ;;
	*) fail "the D-Bus and keyring probe printed no result" ;;
	esac
else
	fail "the D-Bus and keyring probe failed"
fi

echo "check-agy-image: probing for update-host requests at start" >&2
network_name="${name_prefix}-net"
run_child "$container_bin" network create --internal \
	--label "${ownership_label}=${ownership_token}" "$network_name" >/dev/null
run_child "$container_bin" network inspect "$network_name" >"$work/network.json"
if ! owned_by_this_run "$work/network.json" "$network_name"; then
	echo "check-agy-image: network ${network_name} does not carry this run's token" >&2
	exit 1
fi
gateway=$(jq -r '.[0].status.ipv4Gateway // ""' <"$work/network.json")
subnet=$(jq -r '.[0].status.ipv4Subnet // ""' <"$work/network.json")
if ! printf '%s' "$gateway" | grep -Eq '^[0-9]{1,3}(\.[0-9]{1,3}){3}$' ||
	! printf '%s' "$subnet" | grep -Eq '^[0-9]{1,3}(\.[0-9]{1,3}){3}/[0-9]{1,2}$'; then
	echo "check-agy-image: network ${network_name} reports gateway '${gateway}' and subnet '${subnet}'" >&2
	exit 1
fi

probe_log=$work/probe.jsonl
: >"$probe_log"
python3 -I "$probe_proxy" 0.0.0.0 0 "$subnet" "$probe_log" \
	>"$work/proxy.port" 2>"$work/proxy.err" &
proxy_pid=$!
proxy_port=""
for _ in $(seq 1 100); do
	read -r proxy_port <"$work/proxy.port" || true
	[ -z "$proxy_port" ] || break
	kill -0 "$proxy_pid" 2>/dev/null || break
	sleep 0.1
done
case "$proxy_port" in
"" | *[!0-9]*)
	echo "check-agy-image: the probe proxy did not start" >&2
	cat "$work/proxy.err" >&2 || true
	exit 1
	;;
esac
proxy_url="http://${gateway}:${proxy_port}"
proxy_env=(--env "HTTPS_PROXY=$proxy_url" --env "https_proxy=$proxy_url"
	--env "HTTP_PROXY=$proxy_url" --env "http_proxy=$proxy_url")

# The control proves the probe records: git's HTTPS goes through the proxy, so
# its CONNECT must be in the log, and the proxy's refusal must fail it.
if run_guest control "$work/control.out" --network "$network_name" --no-dns \
	"${proxy_env[@]}" "$image_ref" \
	timeout 30 git ls-remote https://example.com/control.git; then
	fail "the control request succeeded, so the probe network has a route besides the proxy"
fi
if ! jq -e -s 'any(.[]; .authority == "example.com:443")' <"$probe_log" >/dev/null; then
	echo "check-agy-image: the probe proxy recorded no control request, so the probe would pass vacuously" >&2
	exit 1
fi

# Signed out, `agy models` is expected to fail for the missing sign-in (spike
# item 6). Its exit status is reported, not judged; `agy --version` must
# succeed, which proves the guest ran the CLI at all.
read -r -d '' start_probe <<'PROBE' || true
mkdir -p "$HOME"
timeout 60 agy models >&2
echo "agy models exited $?" >&2
timeout 60 agy --version
PROBE
if run_guest start "$work/start.out" --network "$network_name" --no-dns \
	"${proxy_env[@]}" "$image_ref" sh -c "$start_probe"; then
	if [ "$(cat "$work/start.out")" != "$pin_version" ]; then
		fail "agy --version on the probe network printed '$(cat "$work/start.out")'"
	fi
else
	fail "the start probe failed before agy --version succeeded"
fi
cat "$work/start.err" >&2 || true

echo "check-agy-image: authorities the probe proxy recorded:" >&2
jq -c '.authority' <"$probe_log" >&2
if jq -e -s 'any(.[]; .authority | ascii_downcase | startswith("auto-updater"))' \
	<"$probe_log" >/dev/null; then
	fail "the CLI asked for an update host at start"
fi

if [ "$failures" -ne 0 ]; then
	echo "check-agy-image: ${image_ref} fails ${failures} check(s)" >&2
	exit 1
fi
echo "check-agy-image: ${image_ref} passes the agy image checks" >&2
