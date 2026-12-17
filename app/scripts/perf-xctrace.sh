#!/usr/bin/env bash
# Record a FreesideMac scenario with xctrace and summarize ai.freeside.app
# signposts and animation hitches into capped freeside-perf-xctrace/v1 JSON.
#
# Usage:
#   perf-xctrace.sh --app <FreesideMac.app> --scenario <name> --out <new-dir> \
#     [--duration S] [--top N]
#
# Scenarios (existing -FreesideMock launch inputs only):
#   list          -FreesideMock YES
#   task-page     -FreesideMock YES -FreesideSelect task-campaign-freeside-ready
#   run-timeline  -FreesideMock YES -FreesideSelect run-freeside-657
#
# Writes trace.trace, record.log, toc.xml, exported XML tables, and
# summary.json inside --out, and writes nothing outside --out.
# Requires macOS with Xcode (xctrace and Swift) and python3.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$SCRIPT_DIR/../.." && pwd)
SUMMARY_PY="$SCRIPT_DIR/perf-xctrace-summary.py"

usage() {
  echo 'usage: perf-xctrace.sh --app <FreesideMac.app> --scenario <list|task-page|run-timeline> --out <new-dir> [--duration S] [--top N]' >&2
  exit 2
}

[[ $(uname -s) == Darwin ]] || { echo 'perf-xctrace.sh requires macOS' >&2; exit 2; }

app_path=''
scenario=''
out_dir=''
duration=5
top_n=20

while [[ $# -gt 0 ]]; do
  case "$1" in
    --app)
      [[ $# -ge 2 ]] || usage
      app_path=$2
      shift 2
      ;;
    --scenario)
      [[ $# -ge 2 ]] || usage
      scenario=$2
      shift 2
      ;;
    --out)
      [[ $# -ge 2 ]] || usage
      out_dir=$2
      shift 2
      ;;
    --duration)
      [[ $# -ge 2 ]] || usage
      duration=$2
      shift 2
      ;;
    --top)
      [[ $# -ge 2 ]] || usage
      top_n=$2
      shift 2
      ;;
    -h|--help)
      usage
      ;;
    *)
      usage
      ;;
  esac
done

[[ -n $app_path && -n $scenario && -n $out_dir ]] || usage
[[ $duration =~ ^[1-9][0-9]*$ ]] || { echo "invalid --duration: $duration" >&2; exit 2; }
[[ $top_n =~ ^[1-9][0-9]*$ ]] || { echo "invalid --top: $top_n" >&2; exit 2; }
[[ ! -e $out_dir ]] || { echo "output directory already exists: $out_dir" >&2; exit 2; }

app_binary="$app_path/Contents/MacOS/FreesideMac"
[[ -x $app_binary ]] || { echo "FreesideMac binary not found or not executable: $app_binary" >&2; exit 2; }

launch_args=(-ApplePersistenceIgnoreState YES -FreesideMock YES)
case "$scenario" in
  list)
    ;;
  task-page)
    launch_args+=(-FreesideSelect task-campaign-freeside-ready)
    ;;
  run-timeline)
    launch_args+=(-FreesideSelect run-freeside-657)
    ;;
  *)
    echo "unknown --scenario: $scenario (expected list, task-page, or run-timeline)" >&2
    exit 2
    ;;
esac

detect_build_config() {
  local app=$1
  local resolved
  resolved=$(cd "$app" && pwd -P)
  case "$resolved" in
    */Build/Products/Debug/*|*/Build/Products/Debug)
      echo Debug
      return
      ;;
    */Build/Products/DebugProd/*|*/Build/Products/DebugProd)
      echo DebugProd
      return
      ;;
    */Build/Products/Release/*|*/Build/Products/Release)
      echo Release
      return
      ;;
  esac
  echo unknown
}

mkdir -p "$out_dir"
out_abs=$(cd "$out_dir" && pwd -P)
trace_path="$out_abs/trace.trace"
record_log="$out_abs/record.log"
toc_xml="$out_abs/toc.xml"

templates=$(xcrun xctrace list templates 2>/dev/null || true)
record_args=()
if printf '%s\n' "$templates" | grep -qx 'Animation Hitches'; then
  record_args=(--template 'Animation Hitches' --instrument os_signpost)
else
  record_args=(--instrument os_signpost)
fi

record_mock() {
  xcrun swift -import-objc-header "$(xcrun --show-sdk-path)/usr/include/notify.h" - \
    "$app_binary" "${launch_args[@]}" -- "${record_args[@]}" \
    --time-limit "${duration}s" --no-prompt --output "$trace_path" <<'SWIFT'
import Darwin
import Foundation

func record() throws -> Int32 {
    let arguments = CommandLine.arguments.dropFirst()
    let separator = arguments.firstIndex(of: "--")!
    let notification = "ai.freeside.trace." + UUID().uuidString
    var token: Int32 = 0
    let started = DispatchSemaphore(value: 0)
    guard notify_register_dispatch(notification, &token, .global(), { _ in started.signal() }) == 0 else {
        print("Cannot register for the xctrace start notification")
        return 1
    }
    let cancelled = DispatchSemaphore(value: 0)
    let signals = [SIGINT, SIGTERM, SIGHUP].map { number in
        signal(number, SIG_IGN)
        let source = DispatchSource.makeSignalSource(signal: number, queue: .global())
        source.setEventHandler { cancelled.signal() }
        source.resume()
        return source
    }
    defer { signals.forEach { $0.cancel() } }
    var attributes: posix_spawnattr_t?
    guard posix_spawnattr_init(&attributes) == 0,
          posix_spawnattr_setflags(&attributes, Int16(POSIX_SPAWN_START_SUSPENDED)) == 0 else {
        print("Cannot configure suspended launch")
        return 1
    }
    var argv = arguments[..<separator].map { strdup($0) } + [nil]
    var child: pid_t = 0
    let result = posix_spawn(&child, arguments.first!, nil, &attributes, &argv, environ)
    guard result == 0 else {
        print("Cannot launch FreesideMac: \(String(cString: strerror(result)))")
        return 1
    }
    let recorder = Process()
    var status: Int32 = 0
    defer {
        if waitpid(child, &status, WNOHANG) == 0 {
            kill(child, SIGKILL)
            waitpid(child, &status, 0)
        }
        if recorder.isRunning { recorder.waitUntilExit() }
    }
    recorder.executableURL = URL(fileURLWithPath: "/usr/bin/xcrun")
    recorder.arguments = ["xctrace", "record"] + Array(arguments.suffix(from: separator + 1))
        + ["--notify-tracing-started", notification, "--attach", String(child)]
    try recorder.run()
    var resumed = false
    while recorder.isRunning {
        if cancelled.wait(timeout: .now() + .milliseconds(50)) == .success || getppid() == 1 {
            print("Recording cancelled")
            return 1
        }
        if !resumed && started.wait(timeout: .now()) == .success {
            resumed = kill(child, SIGCONT) == 0
        }
    }
    recorder.waitUntilExit()
    guard recorder.terminationStatus == 0 else {
        print("xctrace record exited with status \(recorder.terminationStatus)")
        return recorder.terminationStatus
    }
    guard resumed, waitpid(child, &status, WNOHANG) == 0 else {
        print("FreesideMac did not stay running for the recording (wait status \(status))")
        return 1
    }
    return 0
}

exit(try record())
SWIFT
}

if ! record_mock >"$record_log" 2>&1; then
  cat "$record_log" >&2
  exit 1
fi

if grep -qE '^\* \[Error\]|Recording failed with errors' "$record_log"; then
  grep -E '^(Run issues|\* \[Error\]|Recording failed)|Recording failed with errors' "$record_log" >&2 || true
  exit 1
fi

xcrun xctrace export --input "$trace_path" --toc >"$toc_xml"

schemas=$(python3 -I - "$toc_xml" <<'PY'
import sys, xml.etree.ElementTree as ET
root = ET.parse(sys.argv[1]).getroot()
names = {el.attrib.get("schema", "") for el in root.findall('.//run[@number="1"]/data/table')}
signpost = ""
for candidate in ("OSSignpostIntervals", "os-signpost-interval"):
    if candidate in names:
        signpost = candidate
        break
hitches = "hitches" if "hitches" in names else ""
print(f"{signpost}\t{hitches}")
PY
)
IFS=$'\t' read -r signpost_schema hitch_schema <<< "$schemas"

if [[ -z $signpost_schema ]]; then
  echo "no signpost interval table found in $toc_xml" >&2
  exit 1
fi

signposts_xml="$out_abs/signposts.xml"
xcrun xctrace export --input "$trace_path" \
  --xpath "/trace-toc/run[@number=\"1\"]/data/table[@schema=\"$signpost_schema\"]" \
  >"$signposts_xml"

summary_args=(
  --git-sha "$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || echo unknown)"
  --os-version "$(sw_vers -productVersion)"
  --hardware-model "$(sysctl -n hw.model)"
  --build-config "$(detect_build_config "$app_path")"
  --scenario "$scenario"
  --top "$top_n"
)

xml_inputs=("$signposts_xml")
if [[ -n $hitch_schema ]]; then
  hitches_xml="$out_abs/hitches.xml"
  xcrun xctrace export --input "$trace_path" \
    --xpath "/trace-toc/run[@number=\"1\"]/data/table[@schema=\"$hitch_schema\"]" \
    >"$hitches_xml"
  xml_inputs+=("$hitches_xml")
else
  summary_args+=(--hitch-unavailable-reason "hitches table not present in trace TOC")
fi

summary_json="$out_abs/summary.json"
python3 -I "$SUMMARY_PY" "${summary_args[@]}" "${xml_inputs[@]}" >"$summary_json"
printf '%s\n' "$summary_json"
