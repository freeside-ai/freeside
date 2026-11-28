#!/bin/sh
# Hand-run reproduction of the lineup probe's export stall (#3718). Nothing
# runs it automatically; the decision note records what it measured.
#
# Usage: copy_export_stall.sh [--restart] [--stress N] IMAGE [SMALL_IMAGE]
#
# It needs only the Apple container CLI and an image. It mimics the probe's
# container: an --internal network, a container on it sized as the probe is,
# whose command waits for a ready file, removes the copied input, and exits.
# Each case prints, for every runtime call it bounds, the time taken, the exit
# status, the bytes written, and the first lines of stderr:
#
#   baseline     no copy; export after the container stops on its own
#   copy-long    the probe's two copies; one export left to run LONG seconds
#   copy-delay-N the copies; an export started N seconds after the stop
#   copy-delete  the copies; container delete and network delete while the
#                export is still running
#   small-*      copy-long and copy-delete again on SMALL_IMAGE, when given
#   restart-*    with --restart, container system stop and start, then
#                copy-long again. This stops every container on the host, so
#                run it only with the host owner's go-ahead.
#
# With --stress N it runs only these, on IMAGE:
#
#   stress-K     up to N copy cycles, each exported within BUDGET
#   stalled-K    after an export that ran out of BUDGET, the calls the
#                probe's teardown makes, at once: inspect, delete, list, and
#                network delete. The run stops after STALL_MAX (default 1)
#                such cycles. With STALL_BUDGET=900 no cycle is cut short,
#                so each export's time is its whole length.
#   restart-*    as above, with --restart
#
# Tunables: STALL_LONG (default 900), STALL_BUDGET (default 480, the probe's
# export budget; 120 reproduces the incident's), STALL_DELAYS (default
# "30 120 300").
#
# The script creates one container and one network at a time, both named
# stall-repro-<random>, and deletes only those two names.
set -u
umask 077

restart=false
stress=0
while [ $# -gt 0 ]; do
    case $1 in
    --restart) restart=true ;;
    --stress) stress=${2:-}; shift ;;
    *) break ;;
    esac
    shift
done
case $stress in
'' | *[!0-9]*)
    echo "--stress takes a cycle count" >&2
    exit 2
    ;;
esac
if [ $# -lt 1 ] || [ $# -gt 2 ]; then
    echo "usage: $0 [--restart] [--stress N] IMAGE [SMALL_IMAGE]" >&2
    exit 2
fi
image=$1
small=${2:-}
long=${STALL_LONG:-900}
budget=${STALL_BUDGET:-480}
delays=${STALL_DELAYS:-30 120 300}

id=$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')
ctr=stall-repro-$id
net=stall-repro-$id-net
work=$(mktemp -d "${TMPDIR:-/tmp}/stall-repro.XXXXXX")

# bounded LIMIT LABEL CMD... runs CMD with stdout to a file and kills it at
# LIMIT seconds, as the daemon's context deadline does. POSIX sh has no
# locals, so its variables are global; callers don't reuse their names.
bounded() {
    limit=$1 label=$2
    shift 2
    out=$work/out.$$ err=$work/err.$$
    : >"$out"
    start=$(date +%s)
    "$@" >"$out" 2>"$err" &
    pid=$!
    while kill -0 "$pid" 2>/dev/null; do
        if [ $(($(date +%s) - start)) -ge "$limit" ]; then
            kill -9 "$pid" 2>/dev/null
            break
        fi
        sleep 1
    done
    wait "$pid"
    status=$?
    took=$(($(date +%s) - start))
    bytes=$(wc -c <"$out" | tr -d ' ')
    note=
    [ "$took" -ge "$limit" ] && note=" (killed at the ${limit}s limit)"
    printf '%s: %ss status=%s bytes=%s%s\n' "$label" "$took" "$status" "$bytes" "$note"
    if [ -s "$err" ]; then
        head -n 3 "$err" | sed 's/^/    stderr: /'
    fi
    cp "$out" "$work/last"
    rm -f "$out" "$err"
    return "$status"
}

listed() {
    if ! bounded 180 "  container ls -a" container ls -a --format json; then
        echo "  container $ctr: listing failed"
    elif grep -q "\"$ctr\"" "$work/last"; then
        echo "  container $ctr: still listed"
    else
        echo "  container $ctr: absent"
    fi
}

remove_ours() {
    container delete --force "$ctr" >/dev/null 2>&1
    container network delete "$net" >/dev/null 2>&1
}
cleanup() {
    remove_ours
    rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# wait_stopped polls until the container stops on its own, as the probe's
# stop wait does.
wait_stopped() {
    n=0
    while [ "$n" -lt 300 ]; do
        if container inspect "$ctr" 2>/dev/null | grep -q '"state" *: *"stopped"'; then
            echo "  stopped after ${n}s"
            return 0
        fi
        n=$((n + 1))
        sleep 1
    done
    echo "  did not stop within 300s"
    return 1
}

# start_container IMAGE COPY creates the network and the container and, when
# COPY is true, makes the probe's two copies into it while it runs.
start_container() {
    img=$1 copy=$2
    remove_ours
    bounded 120 "  network create" container network create --internal "$net" || return 1
    # The script runs in the container's shell, so nothing expands here.
    # shellcheck disable=SC2016
    script='n=0; while [ ! -f /lineup-probe-ready/ready ]; do n=$((n+1)); [ "$n" -le 60 ] || exit 1; sleep 1; done; rm -rf /lineup-probe-stage; mkdir -p /var/lib/freeside/lineup-probe/out; echo 0 > /var/lib/freeside/lineup-probe/out/status'
    if [ "$copy" = false ]; then
        script='mkdir -p /var/lib/freeside/lineup-probe/out; echo 0 > /var/lib/freeside/lineup-probe/out/status'
    fi
    bounded 180 "  create" container create --name "$ctr" --cpus 4 --memory 1024M \
        --network "$net" --entrypoint /bin/sh -- "$img" -c "$script" || return 1
    bounded 180 "  start" container start "$ctr" || return 1
    if [ "$copy" = true ]; then
        mkdir -p "$work/input" "$work/ready"
        head -c 108 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/input/credential"
        echo ready >"$work/ready/ready"
        bounded 60 "  copy input" container copy "$work/input" "$ctr:/lineup-probe-stage"
        bounded 60 "  copy ready" container copy "$work/ready" "$ctr:/lineup-probe-ready"
    fi
    wait_stopped
}

export_once() {
    bounded "$1" "  export (limit $1s)" container export "$ctr"
}

case_header() {
    echo
    echo "== $1 ($(date -u +%Y-%m-%dT%H:%M:%SZ))"
}

copy_long() {
    case_header "$1-copy-long"
    start_container "$2" true && export_once "$long"
    listed
}

copy_delete() {
    case_header "$1-copy-delete"
    start_container "$2" true || return
    delete_while_exporting
}

# delete_while_exporting starts an export of the stopped container, then
# deletes the container and the network while it runs, as a probe's teardown
# would after its export ran out of budget.
delete_while_exporting() {
    began=$(date +%s)
    container export "$ctr" >"$work/held.tar" 2>/dev/null &
    exporter=$!
    sleep 15
    bounded 180 "  delete while exporting" container delete "$ctr"
    listed
    bounded 180 "  network delete while exporting" container network delete "$net"
    while kill -0 "$exporter" 2>/dev/null && [ $(($(date +%s) - began)) -lt "$budget" ]; do
        sleep 1
    done
    if kill -0 "$exporter" 2>/dev/null; then
        kill -9 "$exporter" 2>/dev/null
        echo "  background export: killed at the ${budget}s limit"
    else
        echo "  background export: finished in $(($(date +%s) - began))s"
    fi
    wait "$exporter" 2>/dev/null
    bounded 180 "  delete after the export ended" container delete "$ctr"
    listed
    bounded 180 "  network delete after the export ended" container network delete "$net"
}

restart_case() {
    remove_ours
    case_header "restart"
    bounded 300 "  system stop" container system stop
    bounded 300 "  system start" container system start
    copy_long restart "$image"
}

echo "container: $(container --version)"
echo "image: $image"
echo "names: $ctr $net"

if [ "$stress" -gt 0 ]; then
    k=1
    stalls=0
    while [ "$k" -le "$stress" ]; do
        case_header "stress-$k"
        if start_container "$image" true; then
            export_once "$budget" >"$work/cycle"
            cat "$work/cycle"
            if grep -q 'killed at the' "$work/cycle"; then
                stalls=$((stalls + 1))
                case_header "stalled-$k"
                bounded 180 "  inspect" container inspect "$ctr"
                bounded 180 "  delete" container delete "$ctr"
                listed
                bounded 180 "  network delete" container network delete "$net"
                [ "$stalls" -ge "${STALL_MAX:-1}" ] && break
            fi
        fi
        k=$((k + 1))
    done
    echo
    echo "$stalls of $((k > stress ? stress : k)) cycles ran out of the ${budget}s budget"
    [ "$restart" = true ] && restart_case
    exit 0
fi

case_header "baseline"
start_container "$image" false && export_once "$budget"

copy_long main "$image"

for delay in $delays; do
    case_header "copy-delay-$delay"
    if start_container "$image" true; then
        sleep "$delay"
        export_once "$budget"
    fi
done

copy_delete main "$image"

if [ -n "$small" ]; then
    case_header "small-baseline"
    start_container "$small" false && export_once "$budget"
    copy_long small "$small"
    copy_delete small "$small"
fi

if [ "$restart" = true ]; then
    restart_case
fi
