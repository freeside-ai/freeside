#!/usr/bin/env bash
# Hermetic regression suite for app/scripts/perf-xctrace-summary.py.
#
# Uses embedded xctrace export XML fixtures whose OSSignpostIntervals and
# hitches schema headers come from a real Xcode 27.2 export and whose rows
# (with id/ref deduplication) are hand-written, so the suite runs on macOS
# and Linux with python3 -I alone, without Instruments or jq.
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
PARSER=${FREESIDE_PERF_XCTRACE_SUMMARY_UNDER_TEST:-$SCRIPT_DIR/../app/scripts/perf-xctrace-summary.py}

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

cat >"$TMP/signposts.xml" <<'XML'
<?xml version="1.0"?>
<trace-query-result>
<node xpath='//trace-toc[1]/run[1]/data[1]/table[56]'>
  <schema name="OSSignpostIntervals">
    <col><mnemonic>start</mnemonic><name>Start</name><engineering-type>start-time</engineering-type></col>
    <col><mnemonic>duration</mnemonic><name>Duration</name><engineering-type>duration</engineering-type></col>
    <col><mnemonic>layout-qualifier</mnemonic><name>Layout ID</name><engineering-type>layout-id</engineering-type></col>
    <col><mnemonic>name</mnemonic><name>Name</name><engineering-type>signpost-name</engineering-type></col>
    <col><mnemonic>category</mnemonic><name>Category</name><engineering-type>category</engineering-type></col>
    <col><mnemonic>subsystem</mnemonic><name>Subsystem</name><engineering-type>subsystem</engineering-type></col>
    <col><mnemonic>identifier</mnemonic><name>Identifier</name><engineering-type>os-signpost-identifier</engineering-type></col>
    <col><mnemonic>process</mnemonic><name>Start Process</name><engineering-type>process</engineering-type></col>
  </schema>
  <row>
    <start-time id="1" fmt="00:00.100.000">100000000</start-time>
    <duration id="2" fmt="10.00 ms">10000000</duration>
    <layout-id id="3" fmt="1">1</layout-id>
    <signpost-name id="4" fmt="bootstrap.fetch">bootstrap.fetch</signpost-name>
    <category id="5" fmt="sync">sync</category>
    <subsystem id="6" fmt="ai.freeside.app">ai.freeside.app</subsystem>
    <os-signpost-identifier id="7" fmt="101">101</os-signpost-identifier>
    <process id="8" fmt="FreesideMac (60775)"><pid id="9" fmt="60775">60775</pid></process>
  </row>
  <row>
    <start-time id="10" fmt="00:00.200.000">200000000</start-time>
    <duration id="11" fmt="20.00 ms">20000000</duration>
    <layout-id ref="3"/>
    <signpost-name ref="4"/>
    <category ref="5"/>
    <subsystem ref="6"/>
    <os-signpost-identifier id="12" fmt="102">102</os-signpost-identifier>
    <process ref="8"/>
  </row>
  <row>
    <start-time id="13" fmt="00:00.300.000">300000000</start-time>
    <duration id="14" fmt="30.00 ms">30000000</duration>
    <layout-id ref="3"/>
    <signpost-name ref="4"/>
    <category ref="5"/>
    <subsystem ref="6"/>
    <os-signpost-identifier id="15" fmt="103">103</os-signpost-identifier>
    <process ref="8"/>
  </row>
  <row>
    <start-time id="16" fmt="00:00.400.000">400000000</start-time>
    <duration id="17" fmt="15.00 ms">15000000</duration>
    <layout-id id="18" fmt="2">2</layout-id>
    <signpost-name id="19" fmt="list.loadTimeline">list.loadTimeline</signpost-name>
    <category id="20" fmt="view">view</category>
    <subsystem ref="6"/>
    <os-signpost-identifier id="21" fmt="104">104</os-signpost-identifier>
    <process ref="8"/>
  </row>
  <row>
    <start-time id="22" fmt="00:00.500.000">500000000</start-time>
    <duration id="23" fmt="25.00 ms">25000000</duration>
    <layout-id ref="18"/>
    <signpost-name ref="19"/>
    <category ref="20"/>
    <subsystem ref="6"/>
    <os-signpost-identifier id="24" fmt="105">105</os-signpost-identifier>
    <process ref="8"/>
  </row>
  <row>
    <start-time id="25" fmt="00:00.600.000">600000000</start-time>
    <duration id="26" fmt="5.50 ms">5500000</duration>
    <layout-id id="27" fmt="3">3</layout-id>
    <signpost-name id="28" fmt="cache.write">cache.write</signpost-name>
    <category id="29" fmt="cache">cache</category>
    <subsystem ref="6"/>
    <os-signpost-identifier id="30" fmt="106">106</os-signpost-identifier>
    <process ref="8"/>
  </row>
  <row>
    <start-time id="31" fmt="00:00.700.000">700000000</start-time>
    <duration id="32" fmt="99.00 ms">99000000</duration>
    <layout-id id="33" fmt="4">4</layout-id>
    <signpost-name id="34" fmt="Layout">Layout</signpost-name>
    <category id="35" fmt="SwiftUI">SwiftUI</category>
    <subsystem id="36" fmt="com.apple.SwiftUI">com.apple.SwiftUI</subsystem>
    <os-signpost-identifier id="37" fmt="107">107</os-signpost-identifier>
    <process ref="8"/>
  </row>
</node>
</trace-query-result>
XML

cat >"$TMP/cutoff.xml" <<'XML'
<?xml version="1.0"?>
<trace-query-result>
<node>
  <schema name="OSSignpostIntervals">
    <col><mnemonic>start</mnemonic><name>Start</name><engineering-type>start-time</engineering-type></col>
    <col><mnemonic>duration</mnemonic><name>Duration</name><engineering-type>duration</engineering-type></col>
    <col><mnemonic>layout-qualifier</mnemonic><name>Layout ID</name><engineering-type>layout-id</engineering-type></col>
    <col><mnemonic>name</mnemonic><name>Name</name><engineering-type>signpost-name</engineering-type></col>
    <col><mnemonic>category</mnemonic><name>Category</name><engineering-type>category</engineering-type></col>
    <col><mnemonic>subsystem</mnemonic><name>Subsystem</name><engineering-type>subsystem</engineering-type></col>
    <col><mnemonic>identifier</mnemonic><name>Identifier</name><engineering-type>os-signpost-identifier</engineering-type></col>
    <col><mnemonic>process</mnemonic><name>Start Process</name><engineering-type>process</engineering-type></col>
    <col><mnemonic>end-process</mnemonic><name>End Process</name><engineering-type>process</engineering-type></col>
    <col><mnemonic>start-thread</mnemonic><name>Start Thread</name><engineering-type>thread</engineering-type></col>
    <col><mnemonic>end-thread</mnemonic><name>End Thread</name><engineering-type>thread</engineering-type></col>
    <col><mnemonic>start-message</mnemonic><name>Start Message</name><engineering-type>os-log-metadata</engineering-type></col>
    <col><mnemonic>end-message</mnemonic><name>End Message</name><engineering-type>os-log-metadata</engineering-type></col>
    <col><mnemonic>start-backtrace</mnemonic><name>Start Backtrace</name><engineering-type>text-backtrace</engineering-type></col>
    <col><mnemonic>end-backtrace</mnemonic><name>End Backtrace</name><engineering-type>text-backtrace</engineering-type></col>
    <col><mnemonic>start-emit-location</mnemonic><name>Start Emit Location</name><engineering-type>return-location</engineering-type></col>
    <col><mnemonic>end-emit-location</mnemonic><name>End Emit Location</name><engineering-type>return-location</engineering-type></col>
    <col><mnemonic>signature</mnemonic><name>Signature</name><engineering-type>os-log-metadata</engineering-type></col>
  </schema>
  <row>
    <start-time>1000000</start-time><duration>4467326175</duration><layout-id id="1">1</layout-id>
    <signpost-name id="2">heartbeat</signpost-name><category id="3">sync</category>
    <subsystem id="4">ai.freeside.app</subsystem><os-signpost-identifier>101</os-signpost-identifier>
    <process id="5" fmt="FreesideMac (42)"/><sentinel/><thread id="6" fmt="Main"/><sentinel/>
    <sentinel/><sentinel/><sentinel/><sentinel/><return-location id="7"/><sentinel/><os-log-metadata id="8"/>
  </row>
  <row>
    <start-time>2000000</start-time><duration>1500000</duration><layout-id ref="1"/>
    <signpost-name ref="2"/><category ref="3"/><subsystem ref="4"/><os-signpost-identifier>102</os-signpost-identifier>
    <process ref="5"/><process ref="5"/><thread ref="6"/><thread ref="6"/>
    <sentinel/><sentinel/><sentinel/><sentinel/><return-location ref="7"/><return-location/><os-log-metadata ref="8"/>
  </row>
</node>
</trace-query-result>
XML

cat >"$TMP/hitches.xml" <<'XML'
<?xml version="1.0"?>
<trace-query-result>
<node xpath='//trace-toc[1]/run[1]/data[1]/table[29]'>
  <schema name="hitches">
    <col><mnemonic>start</mnemonic><name>Start</name><engineering-type>start-time</engineering-type></col>
    <col><mnemonic>duration</mnemonic><name>Duration</name><engineering-type>duration</engineering-type></col>
    <col><mnemonic>process</mnemonic><name>Process</name><engineering-type>process</engineering-type></col>
    <col><mnemonic>is-system</mnemonic><name>Is System</name><engineering-type>boolean</engineering-type></col>
    <col><mnemonic>swap-id</mnemonic><name>Swap ID</name><engineering-type>uint32</engineering-type></col>
    <col><mnemonic>label</mnemonic><name>Swap ID</name><engineering-type>string</engineering-type></col>
    <col><mnemonic>display</mnemonic><name>Display</name><engineering-type>display-name</engineering-type></col>
    <col><mnemonic>narrative-description</mnemonic><name>Potential Issue</name><engineering-type>string</engineering-type></col>
  </schema>
  <row>
    <start-time id="1" fmt="00:00.800.000">800000000</start-time>
    <duration id="2" fmt="18.50 ms">18500000</duration>
    <process id="3" fmt="FreesideMac (60775)"><pid id="4" fmt="60775">60775</pid></process>
    <boolean id="5" fmt="0">0</boolean>
    <uint32 id="6" fmt="1">1</uint32>
    <string id="7" fmt="Swap 1">Swap 1</string>
    <display-name id="8" fmt="Main">Main</display-name>
    <string id="9" fmt="Late commit">Late commit</string>
  </row>
  <row>
    <start-time id="10" fmt="00:01.200.000">1200000000</start-time>
    <duration id="11" fmt="42.00 ms">42000000</duration>
    <process ref="3"/>
    <boolean ref="5"/>
    <uint32 id="12" fmt="2">2</uint32>
    <string id="13" fmt="Swap 2">Swap 2</string>
    <display-name ref="8"/>
    <string id="14" fmt="Expensive render">Expensive render</string>
  </row>
  <row>
    <start-time id="15" fmt="00:01.600.000">1600000000</start-time>
    <duration id="16" fmt="12.00 ms">12000000</duration>
    <process ref="3"/>
    <boolean ref="5"/>
    <uint32 id="17" fmt="3">3</uint32>
    <string id="18" fmt="Swap 3">Swap 3</string>
    <display-name ref="8"/>
    <string ref="9"/>
  </row>
</node>
</trace-query-result>
XML

cat >"$TMP/hitches-empty.xml" <<'XML'
<?xml version="1.0"?>
<trace-query-result>
<node xpath='//trace-toc[1]/run[1]/data[1]/table[29]'>
  <schema name="hitches">
    <col><mnemonic>start</mnemonic><name>Start</name><engineering-type>start-time</engineering-type></col>
    <col><mnemonic>duration</mnemonic><name>Duration</name><engineering-type>duration</engineering-type></col>
    <col><mnemonic>process</mnemonic><name>Process</name><engineering-type>process</engineering-type></col>
  </schema>
</node>
</trace-query-result>
XML

cat >"$TMP/legacy-signposts.xml" <<'XML'
<?xml version="1.0"?>
<trace-query-result>
<node xpath='//trace-toc[1]/run[1]/data[1]/table[1]'>
  <schema name="os-signpost-interval">
    <col><mnemonic>subsystem</mnemonic><name>Subsystem</name><engineering-type>subsystem</engineering-type></col>
    <col><mnemonic>category</mnemonic><name>Category</name><engineering-type>category</engineering-type></col>
    <col><mnemonic>name</mnemonic><name>Name</name><engineering-type>signpost-name</engineering-type></col>
    <col><mnemonic>duration</mnemonic><name>Duration</name><engineering-type>duration</engineering-type></col>
  </schema>
  <row>
    <subsystem id="1" fmt="ai.freeside.app">ai.freeside.app</subsystem>
    <category id="2" fmt="transcript">transcript</category>
    <signpost-name id="3" fmt="transcript.parse">transcript.parse</signpost-name>
    <duration id="4" fmt="3.25 ms">3250000</duration>
  </row>
</node>
</trace-query-result>
XML

cat >"$TMP/malformed.xml" <<'XML'
<?xml version="1.0"?>
<trace-query-result><node><schema name="OSSignpostIntervals"></node>
XML

cat >"$TMP/other-table.xml" <<'XML'
<?xml version="1.0"?>
<trace-query-result>
<node xpath='//trace-toc[1]/run[1]/data[1]/table[1]'>
  <schema name="time-profile">
    <col><mnemonic>time</mnemonic><name>Sample Time</name><engineering-type>sample-time</engineering-type></col>
  </schema>
</node>
</trace-query-result>
XML

cat >"$TMP/missing-col.xml" <<'XML'
<?xml version="1.0"?>
<trace-query-result>
<node xpath='//trace-toc[1]/run[1]/data[1]/table[1]'>
  <schema name="OSSignpostIntervals">
    <col><mnemonic>name</mnemonic><name>Name</name><engineering-type>signpost-name</engineering-type></col>
    <col><mnemonic>category</mnemonic><name>Category</name><engineering-type>category</engineering-type></col>
    <col><mnemonic>subsystem</mnemonic><name>Subsystem</name><engineering-type>subsystem</engineering-type></col>
  </schema>
</node>
</trace-query-result>
XML

cat >"$TMP/dangling-ref.xml" <<'XML'
<?xml version="1.0"?>
<trace-query-result>
<node xpath='//trace-toc[1]/run[1]/data[1]/table[1]'>
  <schema name="OSSignpostIntervals">
    <col><mnemonic>duration</mnemonic><name>Duration</name><engineering-type>duration</engineering-type></col>
    <col><mnemonic>name</mnemonic><name>Name</name><engineering-type>signpost-name</engineering-type></col>
    <col><mnemonic>category</mnemonic><name>Category</name><engineering-type>category</engineering-type></col>
    <col><mnemonic>subsystem</mnemonic><name>Subsystem</name><engineering-type>subsystem</engineering-type></col>
  </schema>
  <row>
    <duration id="1" fmt="1.00 ms">1000000</duration>
    <signpost-name ref="999"/>
    <category id="2" fmt="sync">sync</category>
    <subsystem id="3" fmt="ai.freeside.app">ai.freeside.app</subsystem>
  </row>
</node>
</trace-query-result>
XML

cat >"$TMP/multiple-nodes.xml" <<'XML'
<?xml version="1.0"?>
<trace-query-result>
<node xpath='//trace-toc[1]/run[1]/data[1]/table[1]'>
  <schema name="OSSignpostIntervals">
    <col><mnemonic>duration</mnemonic><name>Duration</name><engineering-type>duration</engineering-type></col>
    <col><mnemonic>name</mnemonic><name>Name</name><engineering-type>signpost-name</engineering-type></col>
    <col><mnemonic>category</mnemonic><name>Category</name><engineering-type>category</engineering-type></col>
    <col><mnemonic>subsystem</mnemonic><name>Subsystem</name><engineering-type>subsystem</engineering-type></col>
  </schema>
</node>
<node xpath='//trace-toc[1]/run[1]/data[1]/table[2]'>
  <schema name="OSSignpostIntervals">
    <col><mnemonic>duration</mnemonic><name>Duration</name><engineering-type>duration</engineering-type></col>
    <col><mnemonic>name</mnemonic><name>Name</name><engineering-type>signpost-name</engineering-type></col>
    <col><mnemonic>category</mnemonic><name>Category</name><engineering-type>category</engineering-type></col>
    <col><mnemonic>subsystem</mnemonic><name>Subsystem</name><engineering-type>subsystem</engineering-type></col>
  </schema>
  <row>
    <duration id="1" fmt="1.00 ms">1000000</duration>
    <signpost-name id="2" fmt="bootstrap.fetch">bootstrap.fetch</signpost-name>
    <category id="3" fmt="sync">sync</category>
    <subsystem id="4" fmt="ai.freeside.app">ai.freeside.app</subsystem>
  </row>
</node>
</trace-query-result>
XML

common_args=(
  --git-sha abcdef123456
  --os-version 27.2.1
  --hardware-model 'Mac16,10'
  --build-config Debug
  --scenario list
)

python3 -I "$PARSER" "${common_args[@]}" "$TMP/cutoff.xml" >"$TMP/cutoff.json"
python3 -I - "$TMP/cutoff.json" <<'PY'
import json, sys

with open(sys.argv[1], encoding="utf-8") as fh:
    interval, = json.load(fh)["intervals"]
assert (interval["name"], interval["count"], interval["total_ms"]) == ("heartbeat", 1, 1.5), interval
PY

python3 -I "$PARSER" "${common_args[@]}" "$TMP/signposts.xml" "$TMP/hitches.xml" >"$TMP/full.json"

python3 -I - "$TMP/full.json" <<'PY'
import json, sys

with open(sys.argv[1], encoding="utf-8") as fh:
    data = json.load(fh)

assert data["schema"] == "freeside-perf-xctrace/v1", data
assert data["subsystem"] == "ai.freeside.app", data
assert data["top_limit"] == 20, data
assert data["environment"] == {
    "git_sha": "abcdef123456",
    "os_version": "27.2.1",
    "hardware_model": "Mac16,10",
    "build_config": "Debug",
    "scenario": "list",
}, data["environment"]

intervals = data["intervals"]
assert len(intervals) == 3, intervals
assert intervals[0] == {
    "category": "sync",
    "name": "bootstrap.fetch",
    "count": 3,
    "total_ms": 60.0,
    "mean_ms": 20.0,
    "p50_ms": 20.0,
    "p95_ms": 29.0,
    "max_ms": 30.0,
}, intervals[0]
assert intervals[1] == {
    "category": "view",
    "name": "list.loadTimeline",
    "count": 2,
    "total_ms": 40.0,
    "mean_ms": 20.0,
    "p50_ms": 20.0,
    "p95_ms": 24.5,
    "max_ms": 25.0,
}, intervals[1]
assert intervals[2] == {
    "category": "cache",
    "name": "cache.write",
    "count": 1,
    "total_ms": 5.5,
    "mean_ms": 5.5,
    "p50_ms": 5.5,
    "p95_ms": 5.5,
    "max_ms": 5.5,
}, intervals[2]

hitches = data["hitches"]
assert hitches["available"] is True, hitches
assert hitches["count"] == 3, hitches
assert hitches["total_ms"] == 72.5, hitches
assert hitches["max_ms"] == 42.0, hitches
assert len(hitches["top"]) == 3, hitches
assert hitches["top"][0] == {
    "duration_ms": 42.0,
    "start_ms": 1200.0,
    "process": "FreesideMac (60775)",
    "display": "Main",
    "description": "Expensive render",
}, hitches["top"][0]
assert hitches["top"][2]["description"] == "Late commit", hitches["top"][2]
PY

python3 -I "$PARSER" "${common_args[@]}" --top 2 "$TMP/signposts.xml" "$TMP/hitches.xml" >"$TMP/top2.json"

python3 -I - "$TMP/top2.json" <<'PY'
import json, sys

with open(sys.argv[1], encoding="utf-8") as fh:
    data = json.load(fh)

assert data["top_limit"] == 2, data
assert [item["name"] for item in data["intervals"]] == ["bootstrap.fetch", "list.loadTimeline"], data["intervals"]
assert data["hitches"]["count"] == 3, data["hitches"]
assert data["hitches"]["total_ms"] == 72.5, data["hitches"]
assert [item["duration_ms"] for item in data["hitches"]["top"]] == [42.0, 18.5], data["hitches"]["top"]
PY

python3 -I "$PARSER" "${common_args[@]}" --top 250 "$TMP/signposts.xml" >"$TMP/no-hitches.json"

python3 -I - "$TMP/no-hitches.json" <<'PY'
import json, sys

with open(sys.argv[1], encoding="utf-8") as fh:
    data = json.load(fh)

assert data["top_limit"] == 100, data
assert data["hitches"] == {"available": False, "reason": "no hitch table exported"}, data["hitches"]
PY

python3 -I "$PARSER" "${common_args[@]}" "$TMP/signposts.xml" "$TMP/hitches-empty.xml" >"$TMP/empty-hitches.json"

python3 -I - "$TMP/empty-hitches.json" <<'PY'
import json, sys

with open(sys.argv[1], encoding="utf-8") as fh:
    data = json.load(fh)

assert data["hitches"] == {
    "available": True,
    "count": 0,
    "total_ms": 0.0,
    "max_ms": 0.0,
    "top": [],
}, data["hitches"]
PY

python3 -I "$PARSER" "${common_args[@]}" "$TMP/legacy-signposts.xml" >"$TMP/legacy.json"

python3 -I - "$TMP/legacy.json" <<'PY'
import json, sys

with open(sys.argv[1], encoding="utf-8") as fh:
    data = json.load(fh)

assert len(data["intervals"]) == 1, data["intervals"]
assert data["intervals"][0]["category"] == "transcript", data["intervals"][0]
assert data["intervals"][0]["name"] == "transcript.parse", data["intervals"][0]
assert data["intervals"][0]["total_ms"] == 3.25, data["intervals"][0]
PY

expect_failure() {
  local label=$1
  shift
  local err_file="$TMP/err-${label}.txt"
  if python3 -I "$PARSER" "$@" >"$TMP/out-${label}.txt" 2>"$err_file"; then
    echo "FAIL: expected non-zero exit for $label" >&2
    exit 1
  fi
  local lines
  lines=$(wc -l <"$err_file" | tr -d ' ')
  if [[ $lines -ne 1 ]]; then
    echo "FAIL: expected one-line error on stderr for $label, got $lines lines:" >&2
    cat "$err_file" >&2
    exit 1
  fi
}

expect_failure malformed "${common_args[@]}" "$TMP/malformed.xml"
expect_failure other-table "${common_args[@]}" "$TMP/other-table.xml"
expect_failure missing-col "${common_args[@]}" "$TMP/missing-col.xml"
expect_failure dangling-ref "${common_args[@]}" "$TMP/dangling-ref.xml"
expect_failure multiple-nodes "${common_args[@]}" "$TMP/multiple-nodes.xml"
grep -Fq "$TMP/multiple-nodes.xml" "$TMP/err-multiple-nodes.txt" || {
  echo "FAIL: expected file path in multiple-nodes error:" >&2
  cat "$TMP/err-multiple-nodes.txt" >&2
  exit 1
}
grep -Fq "found 2" "$TMP/err-multiple-nodes.txt" || {
  echo "FAIL: expected node count in multiple-nodes error:" >&2
  cat "$TMP/err-multiple-nodes.txt" >&2
  exit 1
}
expect_failure hitches-only "${common_args[@]}" "$TMP/hitches.xml"
expect_failure top-zero "${common_args[@]}" --top 0 "$TMP/signposts.xml"

echo "PASS: test-perf-xctrace.sh"
