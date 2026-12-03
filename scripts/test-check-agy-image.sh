#!/usr/bin/env bash
# test-check-agy-image.sh — regression suite for check-agy-image.sh and
# agy-probe-proxy.py.
#
# Drives the checker against a scripted `container` stand-in (the checker
# takes the container executable as its second argument), a stand-in for
# check-agent-image.sh, and a stand-in probe proxy, through the checker's
# FREESIDE_CHECK_AGY_IMAGE_AGENT_CHECK and FREESIDE_CHECK_AGY_IMAGE_PROXY
# overrides. No container runtime and no network: the stand-in writes what a
# guest would have asked the proxy for straight into the proxy's log. The real
# proxy is exercised on its own, on loopback.
#
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
CHECKER=$SCRIPT_DIR/check-agy-image.sh
PROXY=$SCRIPT_DIR/agy-probe-proxy.py
IMAGE=example.test/agent-agy@sha256:$(printf '1%.0s' {1..64})
PIN_SHA256=$(sed -n 's/^ARG AGY_BINARY_SHA256=\(.*\)$/\1/p' "$SCRIPT_DIR/../images/agent-agy/Containerfile")
PIN_VERSION=$(sed -n 's/^ARG AGY_VERSION=\(.*\)$/\1/p' "$SCRIPT_DIR/../images/agent-agy/Containerfile")

for tool in jq python3; do
	command -v "$tool" >/dev/null 2>&1 || {
		echo "test-check-agy-image: $tool is required" >&2
		exit 1
	}
done

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

# Scripted Apple `container` stand-in. STUB_DIR holds the case's state and
# fixtures:
#   live/<name>, net/<name>  objects that exist, each holding its label token
#   runs.log                 one line per `run`: its arguments
#   deletes.log              one line per delete: "container NAME" or
#                            "network NAME"
#   logpath                  the probe log path, written by the proxy stand-in
#   sha256, version          what the binary checks print (default: the pins)
#   secret_service           what the D-Bus and keyring probe prints
#                            (default: "found:")
#   no_control               the control request is not recorded
#   start_log                JSON lines the start probe adds to the probe log
#   keep_live                guests stay after they exit (as if --rm failed)
#   foreign_inspect          inspect reports another token for every guest
#   hang_start               the start probe hangs after writing "hanging"
STUB=$TMP/container
cat >"$STUB" <<'STUB_EOF'
#!/usr/bin/env bash
set -euo pipefail
dir=${STUB_DIR:?}
mkdir -p "$dir/live" "$dir/net"
token_of() { # <args...>: the value of the first --label
	while [ "$#" -gt 0 ]; do
		if [ "$1" = --label ]; then
			printf '%s' "${2#*=}"
			return
		fi
		shift
	done
}
not_found() {
	echo "Error: $1 not found: $2" >&2
	exit 1
}
case "${1:-}" in
run)
	shift
	printf '%s\n' "$*" >>"$dir/runs.log"
	name="" token=$(token_of "$@")
	while [ "$#" -gt 0 ]; do
		case "$1" in
		--name) name=$2; shift 2 ;;
		--progress | --label | --env | --network) shift 2 ;;
		--rm | --no-dns) shift ;;
		*) break ;;
		esac
	done
	shift # the image reference
	printf '%s' "$token" >"$dir/live/$name"
	status=0
	case "$*" in
	"sha256sum /usr/local/bin/agy")
		printf '%s  /usr/local/bin/agy\n' "$(cat "$dir/sha256")"
		;;
	"agy --version")
		cat "$dir/version"
		;;
	"sh -c "*found=*)
		cat "$dir/secret_service"
		;;
	"timeout 30 git ls-remote "*)
		[ -f "$dir/no_control" ] ||
			printf '%s\n' '{"method": "CONNECT", "authority": "example.com:443"}' >>"$(cat "$dir/logpath")"
		echo "fatal: unable to access: CONNECT tunnel failed, response 403" >&2
		status=128
		;;
	"sh -c "*"agy models"*)
		if [ -f "$dir/hang_start" ]; then
			: >"$dir/hanging"
			exec sleep 30
		fi
		[ ! -f "$dir/start_log" ] || cat "$dir/start_log" >>"$(cat "$dir/logpath")"
		echo "agy models exited 1" >&2
		cat "$dir/version"
		;;
	*) status=1 ;;
	esac
	[ -f "$dir/keep_live" ] || rm -f "$dir/live/$name"
	exit "$status"
	;;
inspect)
	[ -f "$dir/live/$2" ] || not_found container "$2"
	token=$(cat "$dir/live/$2")
	[ ! -f "$dir/foreign_inspect" ] || token=someone-else
	printf '[{"id":"%s","configuration":{"id":"%s","labels":{"ai.freeside.agy-image-check.owner":"%s"}}}]\n' "$2" "$2" "$token"
	;;
delete)
	printf 'container %s\n' "$3" >>"$dir/deletes.log"
	rm -f "$dir/live/$3"
	;;
network)
	case "${2:-}" in
	create)
		name=${*: -1}
		token_of "$@" >"$dir/net/$name"
		;;
	inspect)
		[ -f "$dir/net/$3" ] || not_found network "$3"
		printf '[{"id":"%s","configuration":{"labels":{"ai.freeside.agy-image-check.owner":"%s"},"mode":"hostOnly"},"status":{"ipv4Gateway":"192.168.200.1","ipv4Subnet":"192.168.200.0\\/24"}}]\n' "$3" "$(cat "$dir/net/$3")"
		;;
	delete)
		printf 'network %s\n' "$3" >>"$dir/deletes.log"
		rm -f "$dir/net/$3"
		;;
	*) exit 1 ;;
	esac
	;;
*) exit 1 ;;
esac
STUB_EOF
chmod +x "$STUB"

AGENT_CHECK=$TMP/check-agent-image.sh
cat >"$AGENT_CHECK" <<'AGENT_EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >"${STUB_DIR:?}/agent-check.args"
[ ! -f "$STUB_DIR/agent_check_fail" ]
AGENT_EOF

PROXY_STUB=$TMP/proxy.py
cat >"$PROXY_STUB" <<'PROXY_EOF'
import os, sys, time
stub = os.environ["STUB_DIR"]
with open(stub + "/logpath", "w") as f: f.write(sys.argv[4])
with open(stub + "/proxy.args", "w") as f: f.write(" ".join(sys.argv[1:]))
with open(stub + "/proxy.pid", "w") as f: f.write(str(os.getpid()))
print(4321, flush=True)
time.sleep(60)
PROXY_EOF

pass=0
fail=0
CASE=''
CASE_DIR=''
OUT=''
RC=0
case_n=0

begin_case() {
	CASE=$1
	case_n=$((case_n + 1))
	CASE_DIR=$TMP/case-$case_n
	mkdir -p "$CASE_DIR"
	export STUB_DIR=$CASE_DIR
	printf '%s\n' "$PIN_SHA256" >"$CASE_DIR/sha256"
	printf '%s\n' "$PIN_VERSION" >"$CASE_DIR/version"
	printf '%s\n' 'found:' >"$CASE_DIR/secret_service"
	: >"$CASE_DIR/deletes.log"
	: >"$CASE_DIR/runs.log"
	echo "case: $CASE"
}

report_failure() {
	fail=$((fail + 1))
	echo "FAIL [$CASE]: $*"
	printf '%s\n' "$OUT" | sed 's/^/    | /'
}

run_checker() {
	set +e
	OUT=$(FREESIDE_CHECK_AGY_IMAGE_AGENT_CHECK=$AGENT_CHECK \
		FREESIDE_CHECK_AGY_IMAGE_PROXY=$PROXY_STUB \
		bash "$CHECKER" "$IMAGE" "$STUB" 2>&1)
	RC=$?
	set -e
}

assert_rc() {
	if [ "$RC" -eq "$1" ]; then
		pass=$((pass + 1))
	else
		report_failure "exit status $RC, expected $1"
	fi
}

assert_out() {
	case "$OUT" in
	*"$1"*) pass=$((pass + 1)) ;;
	*) report_failure "output missing '$1'" ;;
	esac
}

assert_file_equal() { # <file> <expected> <what>
	actual=$(cat "$1" 2>/dev/null || true)
	if [ "$actual" = "$2" ]; then
		pass=$((pass + 1))
	else
		report_failure "$3: expected '$2', got '$actual'"
	fi
}

# Every object the run created is gone, and the stand-in still holds no
# object of another run's.
assert_nothing_left() {
	left=$(find "$CASE_DIR/live" "$CASE_DIR/net" -type f 2>/dev/null | wc -l | tr -d ' ')
	if [ "$left" = 0 ]; then
		pass=$((pass + 1))
	else
		report_failure "$left object(s) left behind"
	fi
}

network_deletes() {
	grep -c '^network freeside-agy-check-.*-net$' "$CASE_DIR/deletes.log" || true
}

begin_case "a passing image"
run_checker
assert_rc 0
assert_out "passes the agy image checks"
assert_out '"example.com:443"'
assert_file_equal "$CASE_DIR/agent-check.args" "$IMAGE $STUB" "allowlist check arguments"
assert_file_equal "$CASE_DIR/proxy.args" "0.0.0.0 0 192.168.200.0/24 $(cat "$CASE_DIR/logpath")" "proxy arguments"
assert_file_equal "$CASE_DIR/deletes.log" "network $(cd "$CASE_DIR/net" 2>/dev/null; grep -o 'freeside-agy-check-[^ ]*-net' "$CASE_DIR/deletes.log")" "deletes"
assert_nothing_left
# A probe script spans several lines of runs.log; each run starts one.
runs=$(grep -c -- '^--rm --progress none --name ' "$CASE_DIR/runs.log")
launch_env=$(grep -c -- '--env AGY_CLI_DISABLE_AUTO_UPDATE=true --env HOME=/tmp/agy-home' "$CASE_DIR/runs.log")
offline=$(grep -c -- '--network none' "$CASE_DIR/runs.log")
proxied=$(grep -c -- '--no-dns --env HTTPS_PROXY=http://192.168.200.1:4321 --env https_proxy=http://192.168.200.1:4321' "$CASE_DIR/runs.log")
if [ "$runs" = 5 ] && [ "$launch_env" = 5 ] && [ "$offline" = 3 ] && [ "$proxied" = 2 ]; then
	pass=$((pass + 1))
else
	report_failure "runs $runs, with launch env $launch_env, offline $offline, proxied $proxied"
fi
if kill -0 "$(cat "$CASE_DIR/proxy.pid")" 2>/dev/null; then
	report_failure "the probe proxy outlived the check"
else
	pass=$((pass + 1))
fi

begin_case "wrong binary sha256"
printf '%s\n' "$(printf 'a%.0s' {1..64})" >"$CASE_DIR/sha256"
run_checker
assert_rc 1
assert_out "/usr/local/bin/agy has sha256 '$(printf 'a%.0s' {1..64})', not the pinned $PIN_SHA256"
assert_nothing_left

begin_case "wrong version"
printf '%s\n' 1.5.220 >"$CASE_DIR/version"
run_checker
assert_rc 1
assert_out "agy reports version '1.5.220', not the pinned $PIN_VERSION"
assert_nothing_left

begin_case "a D-Bus package present"
printf '%s\n' 'found: dbus-daemon dbus' >"$CASE_DIR/secret_service"
run_checker
assert_rc 1
assert_out "the image carries a D-Bus daemon or keyring provider: dbus-daemon dbus"
assert_nothing_left

begin_case "a secret-service probe that prints nothing"
: >"$CASE_DIR/secret_service"
run_checker
assert_rc 1
assert_out "the D-Bus and keyring probe printed no result"

begin_case "the CLI asks for the update host"
printf '%s\n' '{"method": "CONNECT", "authority": "play.googleapis.com:443"}' \
	'{"method": "CONNECT", "authority": "auto-updater-974169037036.us-central1.run.app:443"}' \
	>"$CASE_DIR/start_log"
run_checker
assert_rc 1
assert_out "the CLI asked for an update host at start"
assert_out '"play.googleapis.com:443"'
assert_nothing_left

begin_case "the probe records no control request"
: >"$CASE_DIR/no_control"
run_checker
assert_rc 1
assert_out "recorded no control request, so the probe would pass vacuously"
assert_nothing_left

begin_case "the allowlist check fails"
: >"$CASE_DIR/agent_check_fail"
run_checker
assert_rc 1
assert_out "fails scripts/check-agent-image.sh"
assert_file_equal "$CASE_DIR/runs.log" "" "runs after a failed allowlist check"

begin_case "cleanup deletes the guests and network this run owns"
: >"$CASE_DIR/keep_live"
run_checker
assert_rc 0
container_deletes=$(grep -c '^container freeside-agy-check-' "$CASE_DIR/deletes.log" || true)
if [ "$container_deletes" = 5 ] && [ "$(network_deletes)" = 1 ]; then
	pass=$((pass + 1))
else
	report_failure "deleted $container_deletes guest(s) and $(network_deletes) network(s), expected 5 and 1"
fi
assert_nothing_left

begin_case "cleanup refuses a guest without this run's token"
: >"$CASE_DIR/keep_live"
: >"$CASE_DIR/foreign_inspect"
run_checker
assert_rc 1
assert_out "does not carry this run's token"
if grep -q '^container ' "$CASE_DIR/deletes.log"; then
	report_failure "deleted a guest that does not carry this run's token"
else
	pass=$((pass + 1))
fi
if [ "$(network_deletes)" = 1 ]; then
	pass=$((pass + 1))
else
	report_failure "the owned network was not deleted"
fi

begin_case "an interrupt still cleans up"
: >"$CASE_DIR/hang_start"
set +e
FREESIDE_CHECK_AGY_IMAGE_AGENT_CHECK=$AGENT_CHECK \
	FREESIDE_CHECK_AGY_IMAGE_PROXY=$PROXY_STUB \
	bash "$CHECKER" "$IMAGE" "$STUB" >"$CASE_DIR/out" 2>&1 &
checker_pid=$!
for _ in $(seq 1 200); do
	[ ! -f "$CASE_DIR/hanging" ] || break
	sleep 0.05
done
kill -TERM "$checker_pid"
wait "$checker_pid"
RC=$?
set -e
OUT=$(cat "$CASE_DIR/out")
assert_rc 130
start_deletes=$(grep -c '^container freeside-agy-check-.*-start$' "$CASE_DIR/deletes.log" || true)
if [ "$start_deletes" = 1 ] && [ "$(network_deletes)" = 1 ]; then
	pass=$((pass + 1))
else
	report_failure "deleted $start_deletes hung guest(s) and $(network_deletes) network(s), expected 1 and 1"
fi
assert_nothing_left
if kill -0 "$(cat "$CASE_DIR/proxy.pid")" 2>/dev/null; then
	report_failure "the probe proxy outlived the interrupt"
else
	pass=$((pass + 1))
fi

# The real proxy, on loopback: it records a request from its subnet and
# refuses it, and drops a connection from outside its subnet unlogged.
proxy_request() { # <port> <request>: prints the response's status line
	python3 -I - "$1" "$2" <<'PY'
import socket, sys
s = socket.create_connection(("127.0.0.1", int(sys.argv[1])), timeout=5)
s.sendall(sys.argv[2].encode())
data = b""
try:
    while True:
        d = s.recv(4096)
        if not d:
            break
        data += d
except OSError:
    pass
print(data.split(b"\r\n", 1)[0].decode() or "closed")
PY
}
start_proxy() { # <subnet> <log>
	python3 -I "$PROXY" 127.0.0.1 0 "$1" "$2" >"$CASE_DIR/port" &
	proxy_pid=$!
	proxy_port=""
	for _ in $(seq 1 100); do
		read -r proxy_port <"$CASE_DIR/port" || true
		[ -z "$proxy_port" ] || break
		sleep 0.05
	done
}

begin_case "the real proxy records and refuses"
start_proxy 127.0.0.0/8 "$CASE_DIR/log"
OUT=$(proxy_request "$proxy_port" $'CONNECT auto-updater.example:443 HTTP/1.1\r\nHost: auto-updater.example:443\r\n\r\n')
assert_out "HTTP/1.1 403 Forbidden"
OUT=$(proxy_request "$proxy_port" $'GET http://plain.example/ HTTP/1.1\r\nHost: plain.example\r\n\r\n')
assert_out "HTTP/1.1 403 Forbidden"
kill "$proxy_pid"
wait "$proxy_pid" 2>/dev/null || true
assert_file_equal "$CASE_DIR/log" '{"method": "CONNECT", "authority": "auto-updater.example:443"}
{"method": "GET", "authority": "plain.example"}' "proxy log"

begin_case "the real proxy drops a peer outside its subnet"
start_proxy 10.0.0.0/8 "$CASE_DIR/log"
: >"$CASE_DIR/log"
OUT=$(proxy_request "$proxy_port" $'CONNECT example.com:443 HTTP/1.1\r\n\r\n')
assert_out "closed"
kill "$proxy_pid"
wait "$proxy_pid" 2>/dev/null || true
assert_file_equal "$CASE_DIR/log" "" "proxy log"

echo "test-check-agy-image: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
