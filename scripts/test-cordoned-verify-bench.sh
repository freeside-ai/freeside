#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
python3 -I - <<'PY'
import copy
import json
from pathlib import Path
import runpy
import unittest

bench = runpy.run_path("scripts/cordoned-verify-bench.py")


class BenchmarkEvidence(unittest.TestCase):
    def test_reused_partition_cannot_count_as_a_fresh_change(self):
        activity = bench["engine_activity"]
        results = ["ok module/engine 7s", "ok module/integration 2s"]
        check = dict(package_results=results)
        self.assertEqual(activity(check), "executed")
        results.append("ok module/integration (cached)")
        self.assertEqual(activity(check), "reused")
        results.pop(0)
        self.assertEqual(activity(check), "missing")

    def test_stale_proof_and_missing_execution(self):
        recipe = json.loads(Path(".freeside/verify.json").read_text())
        paths = list(bench["FIXTURE_EXPECTED_PATHS"])
        proofs = bench["expected_skip_proofs"](recipe, paths)
        self.assertEqual(set(proofs), {1, 2, 5, 6, 7, 8, 9, 10})
        self.assertFalse(bench["expected_skip_proofs"](recipe, paths + [".freeside/verify.json"]))
        report = dict(steps=[], checks=[], applicable_ordinals=[0, 3, 4, 11])
        for i, cmd in enumerate(recipe["commands"]):
            argv = cmd["argv"] if isinstance(cmd, dict) else cmd
            step = dict(argv=argv, exit_code=0)
            if i in proofs:
                step["not_applicable"] = proofs[i]
            else:
                step.update(isolation_class="cordoned_host_process", execution_host_id="daemon")
                report["checks"].append(dict(argv=argv, exit_code=0, ended_by="exited"))
            report["steps"].append(step)

        def errors():
            return bench["inventory_errors"](report, recipe, "daemon-only", paths)

        self.assertEqual(errors(), [])
        report["steps"][1]["not_applicable"] = proofs[2]
        report["checks"].pop()
        self.assertIn("skip_proof_digest_mismatch:1", errors())
        self.assertIn("missing_or_inconsistent_run:11", errors())

    def test_faster_samples_require_matching_work_and_an_idle_host(self):
        check = dict(is_base=False, argv=["daemon"], package_results=["ok module/pkg 1.0s"])
        report = dict(admitted_places=2, checks=[check], milestone_elapsed_sec=400, total_elapsed_sec=401)
        a = dict.fromkeys(bench["WORKLOAD_MATCH_FIELDS"], "same")
        a.update(source_sha="a", cache_mode="warm", cache_state="warm", fresh_change=False, valid=True, shared=False,
                 fingerprint=dict.fromkeys(bench["FINGERPRINT_MATCH_FIELDS"], "same"), report=report)
        b = copy.deepcopy(a)
        b["source_sha"] = "b"
        b["report"]["milestone_elapsed_sec"] = 100
        compare = bench["check_comparison_compatibility"]
        self.assertEqual(compare([a], [b]), [])
        b["shared"] = True
        self.assertIn("side_b_has_no_valid_unshared_trials", compare([a], [b]))
        self.assertEqual(bench["summarize_side"]([a, b])["milestone_median"], 400)
        b["shared"] = False
        b["fingerprint"]["git_sha256"] = "different"
        b["report"]["checks"][0]["package_results"] = ["ok module/other 1.0s"]
        b["cache_state"] = "first-use-cold"
        reasons = compare([a], [b])
        self.assertIn("fingerprint_mismatch:b:git_sha256", reasons)
        self.assertIn("package_inventory_mismatch:b", reasons)
        self.assertIn("unwarmed_private_cache_in_warm_comparison:b", reasons)


unittest.main()
PY
