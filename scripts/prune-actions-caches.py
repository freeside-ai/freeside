#!/usr/bin/env python3
from __future__ import annotations

import argparse
from dataclasses import dataclass
from datetime import datetime, timezone
import json
import re
import subprocess
import sys
from typing import Callable, Sequence
import urllib.parse

DEFAULT_REPO = "freeside-ai/freeside"
DEFAULT_REF = "refs/heads/main"
DEFAULT_KEEP = 2
DEFAULT_KEEP_DEPS = 2
GH_TIMEOUT_SECONDS = 120
MAX_NON_404_FAILURES = 3

REPO_PATTERN = re.compile(r"[A-Za-z0-9._-]+/[A-Za-z0-9._-]+")
PR_MERGE_REF_PATTERN = re.compile(r"refs/pull/(?P<number>[1-9][0-9]*)/merge")
ISO8601_UTC_PATTERN = re.compile(
    r"(?P<base>\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(?P<frac>\d+))?(?P<tz>Z|[+-]\d{2}:\d{2})"
)
PAREN_HTTP_STATUS_PATTERN = re.compile(r"\(HTTP\s+(\d{3})\)")
BARE_HTTP_STATUS_PATTERN = re.compile(r"\bHTTP\s+(\d{3})\b")
TRANSIENT_NETWORK_PATTERN = re.compile(
    r"error connecting to|timed out|timeout|connection reset|connection refused|dial tcp"
    r"|no such host|temporary failure|tls handshake|network is unreachable|unexpected eof"
    r"|broken pipe|context deadline exceeded|\beof\b",
    re.IGNORECASE,
)
STOP_DELETE_HTTP_CODES = frozenset({401, 403, 429})


@dataclass(frozen=True)
class PruneRule:
    name: str
    prefix: str
    pattern: re.Pattern[str]
    group_format: str
    tier: str


PRUNE_RULES: tuple[PruneRule, ...] = (
    PruneRule(
        name="daemon-build-v2",
        prefix="daemon-build-v2-",
        pattern=re.compile(
            r"daemon-build-v2-(?P<os>[^-]+)-(?P<arch>[^-]+)-.+?-(?P<kind>static|rest|integration)-[0-9a-f]{64}-[0-9a-f]{40}"
        ),
        group_format="daemon-build-v2:{os}:{arch}:{kind}",
        tier="sha",
    ),
    PruneRule(
        name="daemon-lint-v1",
        prefix="daemon-lint-v1-",
        pattern=re.compile(
            r"daemon-lint-v1-(?P<os>[^-]+)-(?P<arch>[^-]+)-.+-[0-9a-f]{64}-[0-9a-f]{40}"
        ),
        group_format="daemon-lint-v1:{os}:{arch}",
        tier="sha",
    ),
    PruneRule(
        name="swift-build-v3",
        prefix="swift-build-v3-",
        pattern=re.compile(
            r"swift-build-v3-(?P<os>[^-]+)-(?P<arch>[^-]+)-(?P<build>.+)-[0-9a-f]{40}"
        ),
        group_format="swift-build-v3:{os}:{arch}:{pool}",
        tier="sha",
    ),
    PruneRule(
        name="swift-linux-build-v1",
        prefix="swift-linux-build-v1-",
        pattern=re.compile(
            r"swift-linux-build-v1-(?P<os>[^-]+)-(?P<arch>[^-]+)-.+-[0-9a-f]{40}"
        ),
        group_format="swift-linux-build-v1:{os}:{arch}",
        tier="sha",
    ),
    PruneRule(
        name="swift-comment-tools-build-v1",
        prefix="swift-comment-tools-build-v1-",
        pattern=re.compile(
            r"swift-comment-tools-build-v1-(?P<os>[^-]+)-(?P<arch>[^-]+)-.+-[0-9a-f]{40}"
        ),
        group_format="swift-comment-tools-build-v1:{os}:{arch}",
        tier="sha",
    ),
    PruneRule(
        name="convergence-harness-v2",
        prefix="convergence-harness-v2-",
        pattern=re.compile(
            r"convergence-harness-v2-(?P<os>[^-]+)-(?P<arch>[^-]+)-[0-9a-f]{40}"
        ),
        group_format="convergence-harness-v2:{os}:{arch}",
        tier="sha",
    ),
    PruneRule(
        name="go-mod",
        prefix="go-mod-",
        pattern=re.compile(r"go-mod-(?P<os>[^-]+)-[0-9a-f]{64}"),
        group_format="go-mod:{os}",
        tier="deps",
    ),
    PruneRule(
        name="swiftpm-mirror-v1",
        prefix="swiftpm-mirror-v1-",
        pattern=re.compile(r"swiftpm-mirror-v1-[0-9a-f]{64}"),
        group_format="swiftpm-mirror-v1",
        tier="deps",
    ),
    PruneRule(
        name="app-generate-v1",
        prefix="app-generate-v1-",
        pattern=re.compile(
            r"app-generate-v1-(?P<os>[^-]+)-(?P<arch>[^-]+)-.+-[0-9a-f]{64}"
        ),
        group_format="app-generate-v1:{os}:{arch}",
        tier="deps",
    ),
    PruneRule(
        name="swiftpm",
        prefix="swiftpm-",
        pattern=re.compile(r"swiftpm-(?!mirror-)(?P<os>[^-]+)-(?P<job>.+)-[0-9a-f]{64}"),
        group_format="swiftpm:{os}:{job}",
        tier="deps",
    ),
    PruneRule(
        name="setup-go",
        prefix="setup-go-",
        pattern=re.compile(r"setup-go-(?P<os>[^-]+)-(?P<arch>[^-]+)-.+-[0-9a-f]{64}"),
        group_format="setup-go:{os}:{arch}",
        tier="deps",
    ),
)

PRUNE_RULE_PREFIXES: frozenset[str] = frozenset(rule.prefix for rule in PRUNE_RULES)


@dataclass(frozen=True)
class CacheEntry:
    cache_id: int
    key: str
    ref: str
    size_in_bytes: int
    created_at: datetime
    created_at_raw: str


@dataclass(frozen=True)
class GroupPlan:
    group: str
    limit: int
    kept: tuple[CacheEntry, ...]
    to_delete: tuple[CacheEntry, ...]


@dataclass(frozen=True)
class PrunePlan:
    target_ref: str
    groups: tuple[GroupPlan, ...]
    unmatched: tuple[CacheEntry, ...]
    ignored_other_ref: int
    open_pr_kept: tuple[CacheEntry, ...] = ()

    @property
    def to_delete(self) -> list[tuple[str, CacheEntry]]:
        items: list[tuple[str, CacheEntry]] = []
        for group_plan in self.groups:
            for entry in group_plan.to_delete:
                items.append((group_plan.group, entry))
        return items

    @property
    def before_count(self) -> int:
        return (
            sum(len(g.kept) + len(g.to_delete) for g in self.groups)
            + len(self.unmatched)
            + len(self.open_pr_kept)
        )

    @property
    def before_bytes(self) -> int:
        return (
            sum(e.size_in_bytes for g in self.groups for e in (*g.kept, *g.to_delete))
            + sum(e.size_in_bytes for e in self.unmatched)
            + sum(e.size_in_bytes for e in self.open_pr_kept)
        )

    @property
    def delete_count(self) -> int:
        return sum(len(g.to_delete) for g in self.groups)

    @property
    def delete_bytes(self) -> int:
        return sum(e.size_in_bytes for g in self.groups for e in g.to_delete)

    @property
    def after_count(self) -> int:
        return self.before_count - self.delete_count

    @property
    def after_bytes(self) -> int:
        return self.before_bytes - self.delete_bytes


@dataclass(frozen=True)
class ClassifiedError:
    category: str
    http_code: int | None
    is_transient: bool


class SchemaError(ValueError):
    pass


class ApiError(RuntimeError):
    def __init__(self, message: str, classification: ClassifiedError) -> None:
        super().__init__(message)
        self.classification = classification


def parse_repo(value: str) -> str:
    if not REPO_PATTERN.fullmatch(value):
        raise argparse.ArgumentTypeError(f"invalid --repo: {value!r}")
    owner, name = value.split("/", 1)
    if owner in {".", ".."} or name in {".", ".."}:
        raise argparse.ArgumentTypeError(f"invalid --repo: {value!r}")
    return value


def parse_ref(value: str) -> str:
    if (
        not value.startswith("refs/")
        or len(value) <= len("refs/")
        or any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in value)
    ):
        raise argparse.ArgumentTypeError(f"invalid --ref: {value!r}")
    return value


def parse_positive_int(value: str) -> int:
    if not re.fullmatch(r"[0-9]+", value):
        raise argparse.ArgumentTypeError(f"expected integer >= 1, got {value!r}")
    parsed = int(value)
    if parsed < 1:
        raise argparse.ArgumentTypeError(f"expected integer >= 1, got {value!r}")
    return parsed


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="prune-actions-caches.py",
        description="Prune superseded SHA-keyed GitHub Actions caches.",
    )
    parser.add_argument("--repo", default=DEFAULT_REPO, type=parse_repo)
    parser.add_argument("--ref", default=DEFAULT_REF, type=parse_ref)
    parser.add_argument("--keep", default=DEFAULT_KEEP, type=parse_positive_int)
    parser.add_argument("--keep-deps", default=DEFAULT_KEEP_DEPS, type=parse_positive_int)
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--fail-open", action="store_true")
    parser.add_argument("--prune-closed-prs", action="store_true")
    return parser


def classify_gh_error(stderr: str) -> ClassifiedError:
    paren_matches = PAREN_HTTP_STATUS_PATTERN.findall(stderr)
    if paren_matches:
        code = int(paren_matches[-1])
    else:
        bare_matches = BARE_HTTP_STATUS_PATTERN.findall(stderr)
        code = int(bare_matches[-1]) if bare_matches else None
    if code is not None:
        if code == 404:
            return ClassifiedError("not_found", 404, False)
        if code == 401:
            return ClassifiedError("auth", 401, False)
        if code == 403:
            if "rate limit" in stderr.lower():
                return ClassifiedError("rate_limit", 403, True)
            return ClassifiedError("auth", 403, False)
        if code == 429:
            return ClassifiedError("rate_limit", 429, True)
        if 500 <= code <= 599:
            return ClassifiedError("server_error", code, True)
        return ClassifiedError("api_error", code, False)
    if TRANSIENT_NETWORK_PATTERN.search(stderr):
        return ClassifiedError("network", None, True)
    return ClassifiedError("api_error", None, False)


def parse_iso8601_utc(raw: str) -> datetime:
    match = ISO8601_UTC_PATTERN.fullmatch(raw)
    if match is None:
        raise SchemaError(f"invalid created_at timestamp: {raw!r}")
    base = match.group("base")
    frac = match.group("frac")
    tz = "+00:00" if match.group("tz") == "Z" else match.group("tz")
    normalized = f"{base}.{frac[:6].ljust(6, '0')}{tz}" if frac is not None else f"{base}{tz}"
    try:
        dt = datetime.fromisoformat(normalized)
    except ValueError as exc:
        raise SchemaError(f"invalid created_at timestamp: {raw!r}") from exc
    if dt.tzinfo is None or dt.utcoffset() is None:
        raise SchemaError(f"timestamp missing timezone: {raw!r}")
    return dt.astimezone(timezone.utc)


def decode_and_validate_pages(raw_json: str) -> list[CacheEntry]:
    try:
        pages = json.loads(raw_json)
    except json.JSONDecodeError as exc:
        raise SchemaError(f"malformed JSON from gh api: {exc}") from exc
    if not isinstance(pages, list):
        raise SchemaError(f"expected JSON list of pages, got {type(pages).__name__}")
    by_id: dict[int, CacheEntry] = {}
    for page_index, page in enumerate(pages):
        if not isinstance(page, dict):
            raise SchemaError(
                f"page {page_index}: expected object, got {type(page).__name__}"
            )
        if "actions_caches" not in page or not isinstance(page["actions_caches"], list):
            raise SchemaError(f"page {page_index}: missing or non-list actions_caches")
        for item_index, item in enumerate(page["actions_caches"]):
            if not isinstance(item, dict):
                raise SchemaError(
                    f"page {page_index} entry {item_index}: expected object, got {type(item).__name__}"
                )
            cache_id = item.get("id")
            if type(cache_id) is not int or cache_id <= 0:
                raise SchemaError(
                    f"page {page_index} entry {item_index}: invalid id {cache_id!r}"
                )
            key = item.get("key")
            if type(key) is not str or not key:
                raise SchemaError(
                    f"page {page_index} entry {item_index}: invalid key {key!r}"
                )
            ref = item.get("ref")
            if type(ref) is not str:
                raise SchemaError(
                    f"page {page_index} entry {item_index}: invalid ref {ref!r}"
                )
            size_in_bytes = item.get("size_in_bytes")
            if type(size_in_bytes) is not int or size_in_bytes < 0:
                raise SchemaError(
                    f"page {page_index} entry {item_index}: invalid size_in_bytes {size_in_bytes!r}"
                )
            created_at_raw = item.get("created_at")
            if type(created_at_raw) is not str or not created_at_raw:
                raise SchemaError(
                    f"page {page_index} entry {item_index}: invalid created_at {created_at_raw!r}"
                )
            created_at = parse_iso8601_utc(created_at_raw)
            entry = CacheEntry(
                cache_id=cache_id,
                key=key,
                ref=ref,
                size_in_bytes=size_in_bytes,
                created_at=created_at,
                created_at_raw=created_at_raw,
            )
            existing = by_id.get(cache_id)
            if existing is not None:
                if (
                    existing.key != entry.key
                    or existing.ref != entry.ref
                    or existing.created_at != entry.created_at
                ):
                    raise SchemaError(
                        f"conflicting duplicate cache id {cache_id}: "
                        f"({existing.key!r}, {existing.ref!r}, {existing.created_at_raw!r}) vs "
                        f"({entry.key!r}, {entry.ref!r}, {entry.created_at_raw!r})"
                    )
            else:
                by_id[cache_id] = entry
    return list(by_id.values())


def decode_and_validate_open_prs(raw_json: str) -> frozenset[int]:
    try:
        pages = json.loads(raw_json)
    except json.JSONDecodeError as exc:
        raise SchemaError(f"malformed JSON from gh api: {exc}") from exc
    if not isinstance(pages, list) or not pages:
        raise SchemaError(f"expected non-empty JSON list of pages, got {type(pages).__name__}")
    open_prs: set[int] = set()
    for page_index, page in enumerate(pages):
        if not isinstance(page, list):
            raise SchemaError(
                f"page {page_index}: expected list of pull requests, got {type(page).__name__}"
            )
        for item_index, item in enumerate(page):
            if not isinstance(item, dict):
                raise SchemaError(
                    f"page {page_index} entry {item_index}: expected object, got {type(item).__name__}"
                )
            number = item.get("number")
            if type(number) is not int or number <= 0:
                raise SchemaError(
                    f"page {page_index} entry {item_index}: invalid number {number!r}"
                )
            state = item.get("state")
            if state != "open":
                raise SchemaError(
                    f"page {page_index} entry {item_index}: expected state 'open', got {state!r}"
                )
            open_prs.add(number)
    return frozenset(open_prs)


def classify_key(key: str) -> tuple[str, str] | None:
    for rule in PRUNE_RULES:
        match = rule.pattern.fullmatch(key)
        if match is not None:
            parts = match.groupdict()
            if rule.name == "swift-build-v3":
                parts["pool"] = "self-hosted" if parts["build"].startswith("self-hosted-") else "hosted"
            return rule.group_format.format(**parts), rule.tier
    return None


def build_plan(
    entries: Sequence[CacheEntry],
    target_ref: str,
    keep: int,
    keep_deps: int,
    open_pr_numbers: frozenset[int] | None = None,
) -> PrunePlan:
    if keep < 1 or keep_deps < 1:
        raise ValueError("keep and keep_deps must be >= 1")
    grouped: dict[str, tuple[int, list[CacheEntry]]] = {}
    unmatched: list[CacheEntry] = []
    open_pr_kept: list[CacheEntry] = []
    closed_pr_entries: list[CacheEntry] = []
    ignored_other_ref = 0
    for entry in entries:
        if entry.ref != target_ref:
            if open_pr_numbers is not None:
                pr_match = PR_MERGE_REF_PATTERN.fullmatch(entry.ref)
                if pr_match is not None:
                    pr_number = int(pr_match.group("number"))
                    if pr_number in open_pr_numbers:
                        open_pr_kept.append(entry)
                    else:
                        closed_pr_entries.append(entry)
                    continue
            ignored_other_ref += 1
            continue
        matched = classify_key(entry.key)
        if matched is None:
            unmatched.append(entry)
            continue
        group_name, tier = matched
        limit = keep if tier == "sha" else keep_deps
        if group_name not in grouped:
            grouped[group_name] = (limit, [])
        grouped[group_name][1].append(entry)

    group_plans: list[GroupPlan] = []
    for group_name in sorted(grouped):
        limit, members = grouped[group_name]
        ordered = sorted(
            members,
            key=lambda item: (item.created_at, item.cache_id),
            reverse=True,
        )
        kept = tuple(ordered[:limit])
        to_delete = tuple(ordered[limit:])
        if len(kept) < min(len(ordered), limit):
            raise AssertionError(f"retention invariant violated for {group_name}")
        for doomed in to_delete:
            if doomed.ref != target_ref:
                raise AssertionError(f"ref invariant violated for id={doomed.cache_id}")
        group_plans.append(
            GroupPlan(group=group_name, limit=limit, kept=kept, to_delete=to_delete)
        )

    if closed_pr_entries:
        if open_pr_numbers is None:
            raise AssertionError("closed-pr entries collected without open_pr_numbers")
        ordered_closed = tuple(
            sorted(
                closed_pr_entries,
                key=lambda item: (item.created_at, item.cache_id),
                reverse=True,
            )
        )
        for doomed in ordered_closed:
            pr_match = PR_MERGE_REF_PATTERN.fullmatch(doomed.ref)
            if pr_match is None or int(pr_match.group("number")) in open_pr_numbers:
                raise AssertionError(f"closed-pr invariant violated for id={doomed.cache_id}")
        group_plans.append(
            GroupPlan(group="closed-pr", limit=0, kept=(), to_delete=ordered_closed)
        )

    return PrunePlan(
        target_ref=target_ref,
        groups=tuple(group_plans),
        unmatched=tuple(
            sorted(unmatched, key=lambda item: (item.created_at, item.cache_id), reverse=True)
        ),
        ignored_other_ref=ignored_other_ref,
        open_pr_kept=tuple(
            sorted(open_pr_kept, key=lambda item: (item.created_at, item.cache_id), reverse=True)
        ),
    )


def format_size(num_bytes: int) -> str:
    if num_bytes >= 1_000_000_000:
        return f"{num_bytes / 1e9:.2f} GB"
    return f"{num_bytes / 1e6:.2f} MB"


def run_gh(args: list[str]) -> subprocess.CompletedProcess[str]:
    try:
        return subprocess.run(
            ["gh", *args],
            capture_output=True,
            text=True,
            timeout=GH_TIMEOUT_SECONDS,
            check=False,
        )
    except subprocess.TimeoutExpired as exc:
        raise ApiError(
            f"gh command timed out after {GH_TIMEOUT_SECONDS}s",
            ClassifiedError("network", None, True),
        ) from exc
    except OSError as exc:
        raise ApiError(
            f"failed to execute gh: {exc}",
            ClassifiedError("environment", None, False),
        ) from exc


def fetch_caches(
    repo: str,
    ref: str,
    all_refs: bool = False,
    runner: Callable[[list[str]], subprocess.CompletedProcess[str]] = run_gh,
) -> list[CacheEntry]:
    if all_refs:
        endpoint = f"repos/{repo}/actions/caches?per_page=100"
    else:
        encoded_ref = urllib.parse.quote(ref, safe="")
        endpoint = f"repos/{repo}/actions/caches?per_page=100&ref={encoded_ref}"
    result = runner(["api", "--paginate", "--slurp", endpoint])
    if result.returncode != 0:
        detail = result.stderr.strip() or f"gh api exited with status {result.returncode}"
        raise ApiError(detail, classify_gh_error(detail))
    return decode_and_validate_pages(result.stdout)


def fetch_open_pr_numbers(
    repo: str,
    runner: Callable[[list[str]], subprocess.CompletedProcess[str]] = run_gh,
) -> frozenset[int]:
    endpoint = f"repos/{repo}/pulls?state=open&per_page=100"
    result = runner(["api", "--paginate", "--slurp", endpoint])
    if result.returncode != 0:
        detail = result.stderr.strip() or f"gh api exited with status {result.returncode}"
        raise ApiError(detail, classify_gh_error(detail))
    return decode_and_validate_open_prs(result.stdout)


def print_summary(
    repo: str,
    plan: PrunePlan,
    keep: int,
    keep_deps: int,
    dry_run: bool,
) -> None:
    mode = "dry-run" if dry_run else "live"
    print(
        f"actions-cache-prune repo={repo} ref={plan.target_ref} mode={mode} "
        f"keep={keep} keep-deps={keep_deps}"
    )
    if plan.ignored_other_ref:
        print(f"  ignored non-target-ref entries: {plan.ignored_other_ref}")
    for group_plan in plan.groups:
        kept_bytes = sum(e.size_in_bytes for e in group_plan.kept)
        del_bytes = sum(e.size_in_bytes for e in group_plan.to_delete)
        print(
            f"  {group_plan.group}: keep={len(group_plan.kept)} ({format_size(kept_bytes)}, {kept_bytes} B) "
            f"delete={len(group_plan.to_delete)} ({format_size(del_bytes)}, {del_bytes} B)"
        )
    if plan.open_pr_kept:
        open_pr_bytes = sum(e.size_in_bytes for e in plan.open_pr_kept)
        print(
            f"  open-pr: keep={len(plan.open_pr_kept)} ({format_size(open_pr_bytes)}, {open_pr_bytes} B) delete=0"
        )
    unmatched_bytes = sum(e.size_in_bytes for e in plan.unmatched)
    print(
        f"  unmatched: keep={len(plan.unmatched)} ({format_size(unmatched_bytes)}, {unmatched_bytes} B) delete=0"
    )
    print(
        f"total before={plan.before_count} ({format_size(plan.before_bytes)}, {plan.before_bytes} B) "
        f"planned_delete={plan.delete_count} ({format_size(plan.delete_bytes)}, {plan.delete_bytes} B) "
        f"projected_after={plan.after_count} ({format_size(plan.after_bytes)}, {plan.after_bytes} B)"
    )


def emit_error(message: str, fail_open_transient: bool) -> None:
    prefix = "::warning::" if fail_open_transient else "error: "
    print(f"{prefix}{message}", file=sys.stderr)


def execute_deletes(
    repo: str,
    plan: PrunePlan,
    fail_open: bool,
    runner: Callable[[list[str]], subprocess.CompletedProcess[str]] = run_gh,
) -> int:
    deleted_count = 0
    deleted_bytes = 0
    already_evicted = 0
    failures: list[tuple[int, ClassifiedError, str]] = []

    for group_name, entry in plan.to_delete:
        endpoint = f"repos/{repo}/actions/caches/{entry.cache_id}"
        try:
            result = runner(["api", "-X", "DELETE", endpoint])
        except ApiError as exc:
            failures.append((entry.cache_id, exc.classification, str(exc)))
            print(
                f"delete failed id={entry.cache_id} group={group_name}: {exc}",
                file=sys.stderr,
            )
            if len(failures) >= MAX_NON_404_FAILURES:
                break
            continue

        if result.returncode == 0:
            deleted_count += 1
            deleted_bytes += entry.size_in_bytes
            print(
                f"deleted id={entry.cache_id} created_at={entry.created_at_raw} "
                f"size={entry.size_in_bytes} group={group_name} ref={entry.ref} key={entry.key}"
            )
            continue

        detail = result.stderr.strip() or f"gh api exited with status {result.returncode}"
        classification = classify_gh_error(detail)
        if classification.category == "not_found":
            already_evicted += 1
            print(
                f"already-evicted id={entry.cache_id} group={group_name} key={entry.key}: {detail}",
                file=sys.stderr,
            )
            continue

        failures.append((entry.cache_id, classification, detail))
        print(
            f"delete failed id={entry.cache_id} group={group_name}: {detail}",
            file=sys.stderr,
        )
        if classification.http_code in STOP_DELETE_HTTP_CODES:
            break
        if len(failures) >= MAX_NON_404_FAILURES:
            break

    print(
        f"result deleted={deleted_count} ({format_size(deleted_bytes)}, {deleted_bytes} B) "
        f"already_evicted={already_evicted} failed={len(failures)}"
    )
    if not failures:
        return 0
    all_transient = all(item[1].is_transient for item in failures)
    if fail_open and all_transient:
        emit_error(
            f"cache prune stopped after {len(failures)} transient API error(s): {failures[-1][2]}",
            fail_open_transient=True,
        )
        return 0
    return 1


def main(argv: Sequence[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    ref_desc = "all refs" if args.prune_closed_prs else args.ref
    try:
        entries = fetch_caches(args.repo, args.ref, all_refs=args.prune_closed_prs)
    except ApiError as exc:
        transient_fail_open = args.fail_open and exc.classification.is_transient
        emit_error(
            f"failed to list Actions caches for {args.repo} ({ref_desc}): {exc}",
            fail_open_transient=transient_fail_open,
        )
        return 0 if transient_fail_open else 1
    except SchemaError as exc:
        emit_error(
            f"invalid Actions cache response for {args.repo} ({ref_desc}): {exc}",
            fail_open_transient=False,
        )
        return 1

    open_pr_numbers: frozenset[int] | None = None
    if args.prune_closed_prs:
        has_pr_cache = any(
            entry.ref != args.ref and PR_MERGE_REF_PATTERN.fullmatch(entry.ref) is not None
            for entry in entries
        )
        if has_pr_cache:
            try:
                open_pr_numbers = fetch_open_pr_numbers(args.repo)
            except ApiError as exc:
                transient_fail_open = args.fail_open and exc.classification.is_transient
                emit_error(
                    f"failed to list open pull requests for {args.repo}: {exc}",
                    fail_open_transient=transient_fail_open,
                )
                return 0 if transient_fail_open else 1
            except SchemaError as exc:
                emit_error(
                    f"invalid open pull requests response for {args.repo}: {exc}",
                    fail_open_transient=False,
                )
                return 1
        else:
            open_pr_numbers = frozenset()

    plan = build_plan(
        entries,
        args.ref,
        args.keep,
        args.keep_deps,
        open_pr_numbers=open_pr_numbers,
    )
    print_summary(args.repo, plan, args.keep, args.keep_deps, args.dry_run)

    if args.dry_run:
        for group_name, entry in plan.to_delete:
            print(
                f"would-delete id={entry.cache_id} created_at={entry.created_at_raw} "
                f"size={entry.size_in_bytes} group={group_name} ref={entry.ref} key={entry.key}"
            )
        return 0

    return execute_deletes(args.repo, plan, args.fail_open)


if __name__ == "__main__":
    raise SystemExit(main())
