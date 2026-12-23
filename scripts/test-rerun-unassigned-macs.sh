#!/usr/bin/env bash
# test-rerun-unassigned-macs.sh: hermetic tests for
# scripts/rerun-unassigned-macs.py. A stand-in answers its GitHub requests, so
# nothing reaches the network. Needs python3.
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
python3 -I - "$ROOT" <<'PY'
import importlib.util
from pathlib import Path
import sys
import unittest

sys.dont_write_bytecode = True
path = Path(sys.argv[1]) / "scripts/rerun-unassigned-macs.py"
spec = importlib.util.spec_from_file_location("rerun_unassigned_macs", path)
mod = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = mod
spec.loader.exec_module(mod)

REPO = "example/project"
HEAD = "a" * 40
UNASSIGNED = "The job was not acquired by Runner of type hosted even after multiple attempts"
SUPERSEDED = "Canceling since a higher priority waiting request for pull-request-7 exists"


def job(name, conclusion, runner="", steps=0, message=None):
    return {"id": sum(map(ord, name)), "name": name, "conclusion": conclusion,
            "runner_name": runner, "steps": [{}] * steps, "message": message}


LOST_MAC = job("app / apps (iOS)", "cancelled", message=UNASSIGNED)
RED_GATE = job("required", "failure", runner="linux", steps=3)


class FakeGitHub:
    def __init__(self, jobs, attempt=1, status="completed", conclusion="failure", labels=()):
        self.jobs, self.attempt = jobs, attempt
        self.status, self.conclusion = status, conclusion
        self.pull = {"head": {"sha": HEAD}, "state": "open", "mergeable": True,
                     "labels": [{"name": n} for n in labels]}
        self.reruns = 0
        self.pull_reads = 0
        self.run_reads = 0
        self.on_pull_read = lambda count: None
        self.on_run_read = lambda count: None

    def __call__(self, endpoint, *flags):
        if endpoint.endswith("/rerun-failed-jobs"):
            assert flags == ("--method", "POST"), flags
            self.reruns += 1
            return None
        if "/pulls/" in endpoint:
            self.pull_reads += 1
            self.on_pull_read(self.pull_reads)
            return self.pull
        if endpoint.endswith("/annotations"):
            (found,) = [j for j in self.jobs if f"/{j['id']}/" in endpoint]
            return [{"message": found["message"]}] if found["message"] else []
        if "/jobs?" in endpoint:
            assert f"/attempts/{self.attempt}/" in endpoint, endpoint
            return [{"jobs": self.jobs[:1]}, {"jobs": self.jobs[1:]}]
        assert f"head_sha={HEAD}" in endpoint, endpoint
        self.run_reads += 1
        self.on_run_read(self.run_reads)
        if self.status is None:
            return {"workflow_runs": []}
        run = {"run_attempt": self.attempt, "status": self.status, "conclusion": self.conclusion}
        return {"workflow_runs": [{**run, "id": 5}, {**run, "id": 4, "status": "queued"}]}


class Advance(unittest.TestCase):
    def advance(self, github, may_rerun=True, dry_run=False):
        mod.gh_api = github
        return mod.advance(REPO, 7, HEAD, may_rerun, dry_run)

    def assert_left_alone(self, github, code=mod.EXIT_STOPPED, **kwargs):
        outcome = self.advance(github, **kwargs)
        self.assertIsInstance(outcome, mod.Stop)
        self.assertEqual((outcome.code, github.reruns), (code, 0), outcome.reason)
        return outcome.reason

    def test_reruns_when_only_unassigned_jobs_and_their_gates_are_red(self):
        github = FakeGitHub([
            job("select components", "success", "linux", 3), LOST_MAC, RED_GATE,
            job("daemon / macos (build, test)", "failure", "linux", 2),
        ])
        self.assertIsInstance(self.advance(github), mod.Reran)
        self.assertEqual(github.reruns, 1)

    def test_never_reruns_past_a_failure_or_another_cancellation(self):
        for other in (
            job("daemon / linux (test, store 1/1)", "failure", "linux", 9),
            job("convergence / convergence", "cancelled", "mac", 4),
            job("convergence / convergence", "cancelled", message=SUPERSEDED),
        ):
            with self.subTest(other=other):
                self.assert_left_alone(FakeGitHub([LOST_MAC, other, RED_GATE]))
        self.assertIn("red: required", self.assert_left_alone(FakeGitHub([RED_GATE])))

    def test_leaves_landing_and_closed_pull_requests_alone(self):
        self.assert_left_alone(FakeGitHub([LOST_MAC], labels=["approved"]))
        closed = FakeGitHub([LOST_MAC])
        closed.pull["state"] = "closed"
        self.assert_left_alone(closed)

    def test_a_push_during_the_reads_stops_the_rerun_that_would_cancel_its_checks(self):
        github = FakeGitHub([LOST_MAC])

        def push_after_first_read(count):
            if count == 2:
                github.pull["head"] = {"sha": "b" * 40}

        github.on_pull_read = push_after_first_read
        self.assert_left_alone(github)

    def test_someone_elses_rerun_is_not_repeated(self):
        github = FakeGitHub([LOST_MAC])

        def rerun_after_first_read(count):
            if count == 2:
                github.attempt, github.status, github.conclusion = 2, "queued", None

        github.on_run_read = rerun_after_first_read
        self.assertIn("changed before the rerun", self.advance(github))
        self.assertEqual(github.reruns, 0)

    def test_stops_without_reruns_left_and_on_a_dry_run(self):
        self.assert_left_alone(FakeGitHub([LOST_MAC]), mod.EXIT_STILL_UNASSIGNED, may_rerun=False)
        self.assert_left_alone(FakeGitHub([LOST_MAC]), mod.EXIT_STILL_UNASSIGNED, dry_run=True)

    def test_waits_for_a_running_run_and_ends_on_a_passed_one(self):
        self.assertIsInstance(self.advance(FakeGitHub([], status="in_progress", conclusion=None)), str)
        self.assert_left_alone(FakeGitHub([], conclusion="success"), mod.EXIT_PASSED)


    def test_a_conflicted_pull_request_does_not_wait_for_a_run_that_never_starts(self):
        github = FakeGitHub([], status=None)
        self.assertIsInstance(self.advance(github), str)
        github.pull["mergeable"] = False
        self.assertIn("conflicts", self.assert_left_alone(github))


class Watch(unittest.TestCase):
    def setUp(self):
        mod.time.sleep = lambda seconds: None

    def watch(self, outcomes):
        remaining = iter(outcomes)

        def step(may_rerun):
            outcome = next(remaining)
            if isinstance(outcome, Exception):
                raise outcome
            return outcome

        return mod.watch(step, 2, 1, lambda message: None)

    def test_rides_out_brief_request_failures_and_stops_on_lasting_ones(self):
        error = mod.ApiError("HTTP 502")
        limit = mod.MAX_CONSECUTIVE_API_FAILURES
        passed = mod.Stop(mod.EXIT_PASSED, "passed")
        self.assertEqual(self.watch([error] * (limit - 1) + ["waiting"] + [error, passed]), mod.EXIT_PASSED)
        self.assertEqual(self.watch([error] * limit), mod.EXIT_STOPPED)

    def test_each_invocation_gets_its_own_reruns(self):
        allowed = []

        def step(may_rerun):
            allowed.append(may_rerun)
            return mod.Reran("again") if may_rerun else mod.Stop(mod.EXIT_STILL_UNASSIGNED, "none left")

        for _ in range(2):
            self.assertEqual(mod.watch(step, 2, 1, lambda message: None), mod.EXIT_STILL_UNASSIGNED)
        self.assertEqual(allowed, [True, True, False] * 2)


unittest.main(argv=["test-rerun-unassigned-macs"], verbosity=1)
PY
