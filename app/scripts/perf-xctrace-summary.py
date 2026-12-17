#!/usr/bin/env python3

import argparse
import json
import sys
import xml.etree.ElementTree as ET

SCHEMA_VERSION = "freeside-perf-xctrace/v1"
TARGET_SUBSYSTEM = "ai.freeside.app"
SIGNPOST_SCHEMAS = {"OSSignpostIntervals", "os-signpost-interval"}
HITCH_SCHEMAS = {"hitches"}
MAX_TOP = 100


class ParseError(Exception):
    pass


def register_ids(elem, id_map):
    elem_id = elem.attrib.get("id")
    if elem_id is not None:
        id_map[elem_id] = elem
    for child in elem:
        register_ids(child, id_map)


def resolve_elem(elem, id_map):
    seen = set()
    current = elem
    while "ref" in current.attrib:
        ref = current.attrib["ref"]
        if ref in seen:
            raise ParseError(f"cyclic XML ref '{ref}'")
        seen.add(ref)
        if ref not in id_map:
            raise ParseError(f"unresolved XML ref '{ref}'")
        current = id_map[ref]
    return current


def cell_text(elem, id_map):
    resolved = resolve_elem(elem, id_map)
    if resolved.tag == "sentinel":
        return None
    text = (resolved.text or "").strip()
    if text:
        return text
    fmt = resolved.attrib.get("fmt", "").strip()
    return fmt or None


def cell_ns_to_ms(elem, id_map, field_name):
    resolved = resolve_elem(elem, id_map)
    if resolved.tag == "sentinel":
        return None
    raw = (resolved.text or "").strip()
    if not raw:
        return None
    try:
        ns = int(raw)
    except ValueError as exc:
        raise ParseError(f"invalid integer nanosecond value for {field_name}: {raw!r}") from exc
    return ns / 1_000_000.0


def parse_table_node(path):
    try:
        tree = ET.parse(path)
    except (ET.ParseError, OSError) as exc:
        raise ParseError(f"{path}: {exc}") from exc

    root = tree.getroot()
    if root.tag != "trace-query-result":
        raise ParseError(f"{path}: expected <trace-query-result>, got <{root.tag}>")

    nodes = root.findall("node")
    if not nodes:
        raise ParseError(f"{path}: missing <node> element")
    if len(nodes) > 1:
        raise ParseError(f"{path}: expected 1 <node> element, found {len(nodes)}")
    node = nodes[0]

    schema = node.find("schema")
    if schema is None:
        raise ParseError(f"{path}: missing <schema> element")

    schema_name = schema.attrib.get("name", "")
    columns = {}
    for index, col in enumerate(schema.findall("col")):
        mnemonic = col.findtext("mnemonic")
        if mnemonic:
            columns[mnemonic] = index

    return schema_name, columns, node.findall("row")


def parse_signpost_rows(path, columns, rows):
    required = ("duration", "name", "category", "subsystem")
    missing = [col for col in required if col not in columns]
    if missing:
        raise ParseError(f"{path}: signpost schema missing columns: {', '.join(missing)}")

    dur_idx = columns["duration"]
    name_idx = columns["name"]
    cat_idx = columns["category"]
    sub_idx = columns["subsystem"]
    end_idx = columns.get("end-process", -1)
    min_cols = max(dur_idx, name_idx, cat_idx, sub_idx, end_idx) + 1

    id_map = {}
    grouped = {}
    for row in rows:
        children = list(row)
        for child in children:
            register_ids(child, id_map)
        if len(children) < min_cols:
            raise ParseError(f"{path}: signpost row has {len(children)} columns, expected at least {min_cols}")
        subsystem = cell_text(children[sub_idx], id_map)
        if subsystem != TARGET_SUBSYSTEM:
            continue
        if end_idx >= 0 and resolve_elem(children[end_idx], id_map).tag == "sentinel":
            continue
        category = cell_text(children[cat_idx], id_map)
        name = cell_text(children[name_idx], id_map)
        duration_ms = cell_ns_to_ms(children[dur_idx], id_map, "duration")
        if category is None or name is None or duration_ms is None:
            continue
        grouped.setdefault((category, name), []).append(duration_ms)
    return grouped


def parse_hitch_rows(path, columns, rows):
    if "duration" not in columns:
        raise ParseError(f"{path}: hitch schema missing column: duration")

    dur_idx = columns["duration"]
    start_idx = columns.get("start")
    proc_idx = columns.get("process")
    desc_idx = columns.get("narrative-description")
    display_idx = columns.get("display")

    id_map = {}
    entries = []
    for row in rows:
        children = list(row)
        for child in children:
            register_ids(child, id_map)
        if len(children) <= dur_idx:
            raise ParseError(f"{path}: hitch row has {len(children)} columns, expected at least {dur_idx + 1}")
        duration_ms = cell_ns_to_ms(children[dur_idx], id_map, "duration")
        if duration_ms is None:
            continue
        entry = {"duration_ms": round(duration_ms, 3), "_raw_ms": duration_ms}
        if start_idx is not None and start_idx < len(children):
            start_ms = cell_ns_to_ms(children[start_idx], id_map, "start")
            if start_ms is not None:
                entry["start_ms"] = round(start_ms, 3)
        if proc_idx is not None and proc_idx < len(children):
            process = cell_text(children[proc_idx], id_map)
            if process is not None:
                entry["process"] = process
        if display_idx is not None and display_idx < len(children):
            display = cell_text(children[display_idx], id_map)
            if display is not None:
                entry["display"] = display
        if desc_idx is not None and desc_idx < len(children):
            description = cell_text(children[desc_idx], id_map)
            if description is not None:
                entry["description"] = description
        entries.append(entry)
    return entries


def percentile(sorted_values, pct):
    count = len(sorted_values)
    if count == 0:
        return 0.0
    if count == 1:
        return sorted_values[0]
    pos = (pct / 100.0) * (count - 1)
    low = int(pos)
    high = min(low + 1, count - 1)
    frac = pos - low
    return sorted_values[low] + (sorted_values[high] - sorted_values[low]) * frac


def summarize_intervals(grouped, top_limit):
    summaries = []
    for (category, name), durations in grouped.items():
        durations.sort()
        total = sum(durations)
        count = len(durations)
        summaries.append((
            -total,
            category,
            name,
            {
                "category": category,
                "name": name,
                "count": count,
                "total_ms": round(total, 3),
                "mean_ms": round(total / count, 3),
                "p50_ms": round(percentile(durations, 50), 3),
                "p95_ms": round(percentile(durations, 95), 3),
                "max_ms": round(durations[-1], 3),
            },
        ))
    summaries.sort(key=lambda item: (item[0], item[1], item[2]))
    return [item[3] for item in summaries[:top_limit]]


def summarize_hitches(entries, top_limit):
    if not entries:
        return {
            "available": True,
            "count": 0,
            "total_ms": 0.0,
            "max_ms": 0.0,
            "top": [],
        }
    total = sum(item["_raw_ms"] for item in entries)
    ordered = sorted(entries, key=lambda item: (-item["_raw_ms"], item.get("start_ms", 0.0)))
    top_items = [
        {k: v for k, v in item.items() if k != "_raw_ms"}
        for item in ordered[:top_limit]
    ]
    return {
        "available": True,
        "count": len(entries),
        "total_ms": round(total, 3),
        "max_ms": round(ordered[0]["_raw_ms"], 3),
        "top": top_items,
    }


def build_parser():
    parser = argparse.ArgumentParser(
        description="Summarize xctrace XML exports into freeside-perf-xctrace/v1 JSON."
    )
    parser.add_argument("--git-sha", required=True)
    parser.add_argument("--os-version", required=True)
    parser.add_argument("--hardware-model", required=True)
    parser.add_argument("--build-config", required=True)
    parser.add_argument("--scenario", required=True)
    parser.add_argument("--top", type=int, default=20)
    parser.add_argument("--hitch-unavailable-reason", default="no hitch table exported")
    parser.add_argument("xml_files", nargs="+")
    return parser


def main(argv=None):
    args = build_parser().parse_args(argv)
    if args.top < 1:
        print("error: --top must be at least 1", file=sys.stderr)
        return 2
    top_limit = min(args.top, MAX_TOP)

    signpost_grouped = {}
    saw_signpost = False
    hitch_entries = []
    saw_hitches = False

    try:
        for path in args.xml_files:
            schema_name, columns, rows = parse_table_node(path)
            if schema_name in SIGNPOST_SCHEMAS:
                saw_signpost = True
                parsed = parse_signpost_rows(path, columns, rows)
                for key, values in parsed.items():
                    signpost_grouped.setdefault(key, []).extend(values)
            elif schema_name in HITCH_SCHEMAS:
                saw_hitches = True
                hitch_entries.extend(parse_hitch_rows(path, columns, rows))
            else:
                raise ParseError(f"{path}: unsupported xctrace table schema {schema_name!r}")

        if not saw_signpost:
            raise ParseError("no signpost interval table provided")
    except ParseError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1

    if saw_hitches:
        hitches_summary = summarize_hitches(hitch_entries, top_limit)
    else:
        hitches_summary = {
            "available": False,
            "reason": args.hitch_unavailable_reason,
        }

    output = {
        "schema": SCHEMA_VERSION,
        "subsystem": TARGET_SUBSYSTEM,
        "top_limit": top_limit,
        "environment": {
            "git_sha": args.git_sha,
            "os_version": args.os_version,
            "hardware_model": args.hardware_model,
            "build_config": args.build_config,
            "scenario": args.scenario,
        },
        "intervals": summarize_intervals(signpost_grouped, top_limit),
        "hitches": hitches_summary,
    }
    json.dump(output, sys.stdout, indent=2)
    sys.stdout.write("\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
