#!/usr/bin/env python3
from __future__ import annotations

import argparse
from dataclasses import dataclass
import json
import re
import subprocess
import sys
import time
from typing import Callable

DEFAULT_REPO = "freeside-ai/freeside"
WORKFLOW = "pull-request.yml"
LANDING_LABEL = "approved"
UNASSIGNED_MESSAGE = "not acquired by Runner"
PASSED_CONCLUSIONS = frozenset({"success", "skipped", "neutral"})
GATES_THAT_REPORT_OTHER_JOBS = frozenset({"required", "daemon / macos (build, test)"})
DEFAULT_MAX_RERUNS = 10
DEFAULT_INTERVAL_SECONDS = 60
MAX_CONSECUTIVE_API_FAILURES = 5
GH_TIMEOUT_SECONDS = 120

EXIT_PASSED = 0
EXIT_STOPPED = 1
EXIT_STILL_UNASSIGNED = 3


class ApiError(Exception):
    pass


@dataclass(frozen=True)
class PullRequest:
    head: str
    open: bool
    labels: frozenset[str]
    conflicted: bool


@dataclass(frozen=True)
class Run:
    id: int
    attempt: int
    status: str
    conclusion: str | None


@dataclass(frozen=True)
class Stop:
    code: int
    reason: str


@dataclass(frozen=True)
class Reran:
    reason: str


def gh_api(endpoint: str, *flags: str) -> object:
    try:
        result = subprocess.run(
            ["gh", "api", *flags, endpoint],
            capture_output=True, text=True, timeout=GH_TIMEOUT_SECONDS,
        )
    except subprocess.TimeoutExpired as error:
        raise ApiError(f"{endpoint}: timed out") from error
    if result.returncode != 0:
        raise ApiError(f"{endpoint}: {result.stderr.strip()[:300]}")
    if not result.stdout.strip():
        return None
    try:
        return json.loads(result.stdout)
    except json.JSONDecodeError as error:
        raise ApiError(f"{endpoint}: response is not JSON") from error


def read_pull_request(repo: str, number: int) -> PullRequest:
    pull = gh_api(f"repos/{repo}/pulls/{number}")
    return PullRequest(
        head=pull["head"]["sha"],
        open=pull["state"] == "open",
        labels=frozenset(label["name"] for label in pull["labels"]),
        conflicted=pull["mergeable"] is False,
    )


def read_latest_run(repo: str, head: str) -> Run | None:
    listing = gh_api(
        f"repos/{repo}/actions/workflows/{WORKFLOW}/runs?event=pull_request&head_sha={head}&per_page=100"
    )
    runs = listing["workflow_runs"]
    if not runs:
        return None
    latest = max(runs, key=lambda run: run["id"])
    return Run(latest["id"], latest["run_attempt"], latest["status"], latest["conclusion"])


def read_unsuccessful_jobs(repo: str, run: Run) -> list[dict]:
    pages = gh_api(
        f"repos/{repo}/actions/runs/{run.id}/attempts/{run.attempt}/jobs?per_page=100",
        "--paginate", "--slurp",
    )
    return [
        job for page in pages for job in page["jobs"]
        if job["conclusion"] not in PASSED_CONCLUSIONS
    ]


def never_got_a_runner(repo: str, job: dict) -> bool:
    if job["conclusion"] != "cancelled" or job["runner_name"] or job["steps"]:
        return False
    annotations = gh_api(f"repos/{repo}/check-runs/{job['id']}/annotations")
    return any(UNASSIGNED_MESSAGE in (note["message"] or "") for note in annotations)


def reason_to_leave_alone(pull: PullRequest, watched_head: str) -> str | None:
    if not pull.open:
        return "the pull request is closed"
    if LANDING_LABEL in pull.labels:
        return f"the pull request is labeled {LANDING_LABEL}, so the landing batch owns its reruns"
    if pull.head != watched_head:
        return "the pull request has a new head; run this again to watch it"
    return None


def advance(repo: str, number: int, head: str, may_rerun: bool, dry_run: bool) -> Stop | Reran | str:
    pull = read_pull_request(repo, number)
    if reason := reason_to_leave_alone(pull, head):
        return Stop(EXIT_STOPPED, reason)
    run = read_latest_run(repo, head)
    if run is None and pull.conflicted:
        return Stop(EXIT_STOPPED, "the pull request conflicts with its base, so GitHub starts no checks")
    if run is None:
        return "waiting for the head's first run"
    if run.status != "completed":
        return f"run {run.id} attempt {run.attempt} is {run.status}"
    if run.conclusion == "success":
        return Stop(EXIT_PASSED, f"run {run.id} passed on attempt {run.attempt}")

    unassigned, failed, gates = [], [], []
    for job in read_unsuccessful_jobs(repo, run):
        if job["name"] in GATES_THAT_REPORT_OTHER_JOBS:
            gates.append(job["name"])
            continue
        (unassigned if never_got_a_runner(repo, job) else failed).append(job["name"])
    if failed:
        return Stop(EXIT_STOPPED, f"run {run.id} has failures a rerun must not hide: {', '.join(failed)}")
    if not unassigned:
        return Stop(
            EXIT_STOPPED,
            f"run {run.id} ended {run.conclusion} with every job assigned a runner; red: {', '.join(gates) or 'none'}",
        )
    names = ", ".join(unassigned)
    if not may_rerun:
        return Stop(EXIT_STILL_UNASSIGNED, f"no runner on attempt {run.attempt} and no reruns left for: {names}")
    if dry_run:
        return Stop(EXIT_STILL_UNASSIGNED, f"would rerun run {run.id} attempt {run.attempt} for: {names}")

    if read_latest_run(repo, head) != run:
        return f"run {run.id} changed before the rerun; reading it again"
    if reason := reason_to_leave_alone(read_pull_request(repo, number), head):
        return Stop(EXIT_STOPPED, reason)
    gh_api(f"repos/{repo}/actions/runs/{run.id}/rerun-failed-jobs", "--method", "POST")
    return Reran(f"reran run {run.id} after attempt {run.attempt} for: {names}")


def watch(
    step: Callable[[bool], Stop | Reran | str], max_reruns: int, interval: int, report: Callable[[str], None],
) -> int:
    failures = reruns = 0
    last = None
    while True:
        try:
            outcome = step(reruns < max_reruns)
            failures = 0
        except ApiError as error:
            failures += 1
            if failures >= MAX_CONSECUTIVE_API_FAILURES:
                report(f"stopping: {error}")
                return EXIT_STOPPED
            outcome = f"GitHub request failed, trying again: {error}"
        if isinstance(outcome, Stop):
            report(outcome.reason)
            return outcome.code
        if isinstance(outcome, Reran):
            reruns += 1
            outcome = outcome.reason
        if outcome != last:
            report(outcome)
            last = outcome
        time.sleep(interval)


def positive_int(value: str) -> int:
    number = int(value)
    if number < 1:
        raise argparse.ArgumentTypeError("must be at least 1")
    return number


def repository(value: str) -> str:
    if not re.fullmatch(r"[A-Za-z0-9._-]+/[A-Za-z0-9._-]+", value):
        raise argparse.ArgumentTypeError("must be owner/name")
    return value


def main() -> int:
    parser = argparse.ArgumentParser(
        description="Watch one unapproved pull request and rerun the jobs GitHub never assigned a "
        "runner, until its checks pass. See docs/ci-runners.md.",
        epilog="Exit codes: 0 the checks passed; 1 stopped, with the reason printed; 2 usage; "
        "3 GitHub still assigns no runner.",
    )
    parser.add_argument("pull_request", type=positive_int)
    parser.add_argument("--repo", type=repository, default=DEFAULT_REPO)
    parser.add_argument("--max-reruns", type=positive_int, default=DEFAULT_MAX_RERUNS)
    parser.add_argument("--interval", type=positive_int, default=DEFAULT_INTERVAL_SECONDS)
    parser.add_argument("--dry-run", action="store_true", help="name the rerun without requesting it")
    args = parser.parse_args()

    def report(message: str) -> None:
        print(f"{time.strftime('%H:%M:%S')} #{args.pull_request}: {message}", flush=True)

    try:
        head = read_pull_request(args.repo, args.pull_request).head
    except ApiError as error:
        report(f"stopping: {error}")
        return EXIT_STOPPED
    return watch(
        lambda may_rerun: advance(args.repo, args.pull_request, head, may_rerun, args.dry_run),
        args.max_reruns, args.interval, report,
    )


if __name__ == "__main__":
    sys.exit(main())
