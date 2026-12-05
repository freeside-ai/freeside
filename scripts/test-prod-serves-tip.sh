#!/usr/bin/env bash
# prod-serves-tip.py against synthetic read-prod.py reports: one case per
# blocked reason, a serving case, #3475's case (an approved recipe older
# than the tip's, with an unanswered policy refusal at the tip), and the
# usage and unreadable-report exits. No network and no daemon.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
python3 -I -B - "$root" <<'PY'
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

root = Path(sys.argv[1])
script = root / 'scripts/prod-serves-tip.py'

TIP = 'e' * 40
OLD = 'sha256:' + 'a' * 64
RECIPE = b'{"version":"verify-recipe-v1","steps":[]}\n'
NEW = 'sha256:' + hashlib.sha256(RECIPE).hexdigest()
IMAGE_ID = 'sha256:' + '1' * 64


def report(**project):
    serving = {
        'project_id': 'freeside', 'repository': 'Acme/Widgets', 'repository_id': 42,
        'approved_recipe': NEW, 'approved_recipes': sorted([OLD, NEW]),
        'admitted_image': {'id': IMAGE_ID, 'image_ref': 'ghcr.io/acme/widgets@sha256:' + '2' * 64,
                           'commit_sha': TIP, 'recipe_digest': NEW, 'advanced_at': '2026-12-05T09:00:00Z'},
        'tip': {'branch': 'main', 'tip_sha': TIP, 'observed_at': '2026-12-05T09:00:00Z', 'upkeep_tip_sha': TIP},
        'latest_refusal': None,
    }
    serving.update(project)
    return {
        'installed': {'build_commit': 'f' * 40, 'dirty': False},
        'project_images': [{'project_id': 'other', 'repository': 'acme/other', 'repository_id': 7,
                            'approved_recipe': None, 'approved_recipes': [], 'admitted_image': None,
                            'tip': None, 'latest_refusal': None}, serving],
    }


def refusal(**fields):
    value = {'id': 'sha256:' + '3' * 64, 'tip_sha': TIP, 'class': 'policy',
             'findings': [{'clause': 'recipe_changed', 'detail': 'the recipe changed'}],
             'measured_from_image_id': IMAGE_ID, 'recorded_at': '2026-12-05T09:00:00Z', 'answered': False}
    value.update(fields)
    return value


class ProdServesTip(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='prod-serves-tip.'))
        self.addCleanup(shutil.rmtree, self.tmp)
        self.recipe = self.tmp / 'verify.json'
        self.recipe.write_bytes(RECIPE)

    def run_check(self, stdin, *args):
        argv = list(args) or ['--repository', 'acme/widgets', '--tip', TIP, '--recipe', str(self.recipe)]
        return subprocess.run([sys.executable, '-I', str(script), *argv],
                              input=stdin, capture_output=True, text=True)

    def verdict(self, value, want_exit):
        done = self.run_check(json.dumps(value))
        self.assertEqual(done.returncode, want_exit, done.stderr)
        return json.loads(done.stdout)

    def blocked(self, value, reason):
        result = self.verdict(value, 1)
        self.assertEqual((result['verdict'], result['reason']), ('blocked', reason))
        self.assertTrue(result['owner_action'])
        return result

    def test_serves(self):
        result = self.verdict(report(), 0)
        self.assertEqual((result['verdict'], result['reason'], result['owner_action']), ('serves', None, None))
        evidence = result['evidence']
        self.assertEqual(evidence['tip_recipe_digest'], NEW)
        self.assertEqual(evidence['project_id'], 'freeside')
        self.assertEqual(evidence['prod_build_commit'], 'f' * 40)
        self.assertTrue(evidence['digest_approved'])
        self.assertTrue(evidence['upkeep_measured_tip'])

    def test_serves_past_an_answered_refusal(self):
        self.verdict(report(latest_refusal=refusal(answered=True)), 0)

    def test_serves_past_a_refusal_of_another_tip_or_image(self):
        self.verdict(report(latest_refusal=refusal(tip_sha='d' * 40)), 0)
        self.verdict(report(latest_refusal=refusal(measured_from_image_id='sha256:' + '9' * 64)), 0)

    def test_no_control(self):
        value = report()
        value['project_images'] = 'not read: prod advertises no control socket'
        result = self.blocked(value, 'no_control')
        self.assertIn('start prod', result['owner_action'])
        self.assertEqual(result['evidence']['project_images'], value['project_images'])

    def test_unreadable_section_from_an_older_prod(self):
        value = report()
        value['project_images'] = 'not read: GET /project-images: HTTP 404: no route'
        result = self.blocked(value, 'unreadable')
        self.assertIn('#4064', result['owner_action'])
        self.assertIn(value['project_images'], result['owner_action'])

    def test_no_project(self):
        value = report()
        del value['project_images'][1]
        self.assertIn('onboard acme/widgets', self.blocked(value, 'no_project')['owner_action'])

    def test_no_image(self):
        self.blocked(report(admitted_image=None), 'no_image')

    def test_refused_names_the_class_action(self):
        for cls, words in (('policy', '#4063'), ('repair', 'image-repair'), ('host_fault', 'builder'),
                           ('go_module_delta', 'opens no task'), ('unknown_class', 'freesided inspect images')):
            with self.subTest(cls):
                result = self.blocked(report(latest_refusal=refusal(**{'class': cls})), 'refused')
                self.assertIn(words, result['owner_action'])

    def test_recipe_not_approved(self):
        self.blocked(report(approved_recipes=[OLD]), 'recipe_not_approved')

    def test_image_not_built(self):
        image = dict(report()['project_images'][1]['admitted_image'], recipe_digest=OLD)
        self.blocked(report(admitted_image=image), 'image_not_built')

    def test_approved_recipe_differs_after_an_adoption(self):
        result = self.blocked(report(approved_recipe=OLD), 'approved_recipe_differs')
        self.assertIn('#4089', result['owner_action'])
        self.assertIn(NEW, result['owner_action'])

    def test_issue_3475(self):
        image = dict(report()['project_images'][1]['admitted_image'], recipe_digest=OLD, commit_sha='c' * 40)
        value = report(approved_recipe=OLD, approved_recipes=[OLD], admitted_image=image,
                       latest_refusal=refusal())
        result = self.blocked(value, 'refused')
        self.assertIn('adoption card', result['owner_action'])
        self.assertFalse(result['evidence']['digest_approved'])
        self.assertEqual(result['evidence']['image']['recipe_digest'], OLD)
        self.assertEqual(result['evidence']['tip_recipe_digest'], NEW)

    def test_issue_3475_before_upkeep_refuses(self):
        image = dict(report()['project_images'][1]['admitted_image'], recipe_digest=OLD)
        value = report(approved_recipe=OLD, approved_recipes=[OLD], admitted_image=image, tip=None)
        result = self.blocked(value, 'recipe_not_approved')
        self.assertFalse(result['evidence']['upkeep_measured_tip'])

    def test_unreadable_report(self):
        for stdin in ('not json', json.dumps({'installed': {}}), json.dumps({'project_images': 7})):
            with self.subTest(stdin):
                done = self.run_check(stdin)
                self.assertEqual(done.returncode, 2)
                self.assertIn('unreadable report', done.stderr)

    def test_usage(self):
        for argv in (['--repository', 'acme', '--tip', TIP, '--recipe', str(self.recipe)],
                     ['--repository', 'acme/widgets', '--tip', 'HEAD', '--recipe', str(self.recipe)],
                     ['--repository', 'acme/widgets', '--tip', TIP, '--recipe', str(self.tmp / 'missing')]):
            with self.subTest(argv):
                self.assertEqual(self.run_check(json.dumps(report()), *argv).returncode, 2)


if __name__ == '__main__':
    result = unittest.main(argv=['prod-serves-tip'], exit=False, verbosity=1).result
    sys.exit(0 if result.wasSuccessful() else 1)
PY
