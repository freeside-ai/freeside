#!/usr/bin/env bash
# ci-run-durations.sh --cohort over synthetic runs in the job layout of
# pull-request.yml and the push workflows, with a stand-in gh; no network.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
python3 -I -B - "$root" <<'PY'
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

root = Path(sys.argv[1])

FAKE_GH = '''#!/usr/bin/env python3
import os, re, sys
from pathlib import Path
fixtures = Path(os.environ['FAKE_GH_DIR'])
path = next(a for a in sys.argv if a.startswith('repos/'))
with open(fixtures / 'calls', 'a') as calls:
    calls.write(path + '\\n')
run = re.search(r'/runs/(\\d+)', path).group(1)
kind = 'jobs' if '/jobs?' in path else 'run' if '/attempts/' in path else 'original'
print((fixtures / f'{run}-{kind}.json').read_text())
'''

LINUX, FLEET, HOSTED = 'ubuntu-latest', 'fleet-mini', 'xcode-27'
CONVERGENCE = 'convergence / convergence (real daemon + Swift client)'
MAIN_MACOS = 'macos (test, rest + freesided + store + engine + publish + integration 1-3/3)'


def stamp(seconds):
    return '2026-12-20T%02d:%02d:%02dZ' % (seconds // 3600, seconds // 60 % 60, seconds % 60)


def job(name, created, started, completed, label=LINUX, conclusion='success', runner='runner'):
    return {'run_id': 1, 'run_attempt': 1, 'name': name, 'status': 'completed', 'conclusion': conclusion,
            'labels': [label], 'runner_name': runner, 'created_at': stamp(created),
            'started_at': stamp(started), 'completed_at': stamp(completed),
            'steps': [{'name': 'work', 'status': 'completed', 'conclusion': conclusion,
                       'started_at': stamp(started), 'completed_at': stamp(completed)}]}


def skipped(name, label=LINUX):
    return dict(job(name, 12, 12, 12, label, 'skipped', ''), steps=[])


def unassigned(name, label=HOSTED):
    return dict(job(name, 12, 900, 899, label, 'cancelled', ''), steps=[])


def pull_request(*work):
    return [job('select components', 2, 5, 10), job('commit-messages / check', 2, 4, 9), *work,
            job('required', 182, 185, 190)]


def daemon_linux(prefix='daemon / '):
    shards = [f'{kind} 1/1' for kind in ('rest', 'freesided', 'store', 'engine', 'publish')]
    shards += [f'integration {i}/3' for i in (1, 2, 3)]
    return [job(prefix + 'linux (build, vet)', 12, 15, 60), job(prefix + 'linux (lint)', 12, 15, 50),
            *(job(f'{prefix}linux (test, {shard})', 12, 20, 100) for shard in shards),
            job(prefix + 'linux (build, test, vet, lint)', 101, 104, 110)]


def convergence(label):
    return job(CONVERGENCE, 12, 30, 180, label)


def app_jobs(label):
    return [job('app / apps (iOS)', 12, 20, 120, label), job('app / linux (FreesideModel)', 12, 20, 90),
            skipped('app / swift build cache (main)', FLEET)]


def daemon_pull_request(label=FLEET):
    return pull_request(*daemon_linux(), skipped('daemon / macos (build, test)'),
                        skipped('daemon / macos-main queue wait'), convergence(label), skipped('app'))


def scripts_jobs():
    return [job(f'scripts / lint and test ({i}/3)', 12, 20, 160) for i in (1, 2, 3)]


def daemon_push():
    return [*daemon_linux(''), job('macos-main queue wait', 2, 5, 605), job(MAIN_MACOS, 606, 610, 1010, FLEET),
            skipped('macos (test, ${{ matrix.kind }} ${{ matrix.index }}/${{ matrix.count }})', HOSTED),
            job('macos (build, test)', 1012, 1015, 1020)]


def changed(jobs, name, **values):
    assert any(j['name'] == name for j in jobs)
    return [dict(j, **values) if j['name'] == name else j for j in jobs]


class Cohort(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        fake = self.directory / 'gh'
        fake.write_text(FAKE_GH)
        fake.chmod(0o755)
        self.samples = []

    def add(self, jobs, *, cohort='baseline', attempt=1, event='pull_request', workflow='pull-request',
            conclusion='success', status='completed', total=None, original_created=0, created=0, run=None,
            sample=None):
        number = len(self.samples) + 1
        self.samples.append(dict({'cohort': cohort, 'run': number, 'attempt': attempt}, **(sample or {})))
        details = {'id': number, 'run_attempt': attempt, 'head_sha': 'head', 'created_at': stamp(created),
                   'event': event, 'path': f'.github/workflows/{workflow}.yml', 'head_branch': 'main',
                   'status': status, 'conclusion': conclusion, 'pull_requests': []}
        owned = [{**j, 'run_id': j['run_id'] if j['run_id'] != 1 else number,
                  'run_attempt': j['run_attempt'] if j['run_attempt'] != 1 else attempt} for j in jobs]
        pages = [{'total_count': len(owned) if total is None else total, 'jobs': owned}]
        for kind, value in (('run', dict(details, **(run or {}))), ('jobs', pages),
                            ('original', {'id': number, 'created_at': stamp(original_created)})):
            (self.directory / f'{number}-{kind}.json').write_text(json.dumps(value))

    def run_tool(self):
        (self.directory / 'calls').write_text('')
        (self.directory / 'samples.json').write_text(json.dumps(self.samples))
        env = dict(os.environ, PATH=str(self.directory) + os.pathsep + os.environ['PATH'],
                   FAKE_GH_DIR=str(self.directory))
        return subprocess.run(['bash', str(root / 'scripts/ci-run-durations.sh'), '--cohort',
                               str(self.directory / 'samples.json'), '--out', str(self.directory / 'out')],
                              env=env, capture_output=True, text=True)

    def report(self):
        result = self.run_tool()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.table = [line.split('\t') for line in result.stdout.splitlines()]
        return json.loads((self.directory / 'out/report.json').read_text())

    def test_daemon_pull_request_in_the_current_layout(self):
        self.add(daemon_pull_request())
        sample = self.report()['samples'][0]
        self.assertTrue(sample['complete'], sample.get('error'))
        self.assertEqual(sample['class'], 'fleet-mini:daemon')
        self.assertEqual([step['job'] for step in sample['critical_path']],
                         ['select components', CONVERGENCE, 'required'])
        self.assertEqual((sample['wall_seconds'], sample['path_execution_seconds'],
                          sample['path_queue_seconds'], sample['path_handoff_seconds']), (190, 160, 24, 6))
        self.assertEqual((sample['longest_job'], sample['longest_job_seconds']), (CONVERGENCE, 150))

    def test_each_pull_request_class(self):
        cases = [('app+daemon', lambda pool: [*daemon_linux(), *app_jobs(pool), convergence(pool)]),
                 ('app', lambda pool: [*app_jobs(pool), convergence(pool)]),
                 ('daemon', lambda pool: [*daemon_linux(), convergence(pool), *scripts_jobs()]),
                 ('scripts', lambda pool: [*scripts_jobs(),
                                           job('scripts / Mac installer real-Swift matrix', 12, 20, 170, pool)])]
        want = []
        for pool in (FLEET, HOSTED):
            for name, work in cases:
                self.add(pull_request(*work(pool)))
                want.append(f'{pool}:{name}')
        self.add(pull_request(*scripts_jobs(), skipped('scripts / Mac installer real-Swift matrix', FLEET)))
        self.add(pull_request(skipped('daemon'), skipped('app'), skipped('scripts')))
        want += ['scripts-only', 'docs-or-tiny']
        samples = self.report()['samples']
        self.assertEqual([s['class'] for s in samples], want)
        self.assertEqual([s.get('error') for s in samples], [None] * len(want))

    def test_push_runs_need_no_required_job_and_count_the_wait_job_as_queue(self):
        self.add(daemon_push(), event='push', workflow='daemon-ci')
        self.add([job('swift build cache (main)', 2, 10, 60, FLEET)], event='push', workflow='app-ci')
        self.add([job(f'lint and test ({i}/3)', 2, 10, 60) for i in (1, 2, 3)], event='push', workflow='scripts-ci')
        samples = self.report()['samples']
        self.assertEqual([s['class'] for s in samples], ['main:daemon-ci', 'main:app-ci', 'main:scripts-ci'])
        self.assertEqual([s.get('error') for s in samples], [None] * 3)
        daemon = samples[0]
        self.assertEqual((daemon['wall_seconds'], daemon['path_execution_seconds'], daemon['path_queue_seconds'],
                          daemon['path_handoff_seconds']), (1020, 405, 610, 5))
        self.assertEqual(daemon['longest_job'], MAIN_MACOS)

    def test_classes_report_medians_losses_and_fleet_seconds_of_every_run(self):
        self.add(daemon_pull_request())
        slower = changed(daemon_pull_request(), CONVERGENCE, completed_at=stamp(200))
        self.add(changed(slower, 'required', created_at=stamp(202), started_at=stamp(205), completed_at=stamp(230)))
        failed = changed(daemon_pull_request(), CONVERGENCE, conclusion='failure')
        self.add(changed(failed, 'required', conclusion='failure'), conclusion='failure')
        lost = [unassigned(j['name']) if j['name'] == CONVERGENCE else j for j in daemon_pull_request(HOSTED)]
        self.add(changed(lost, 'required', conclusion='failure'), conclusion='failure')
        self.add(changed(lost, 'required', conclusion='cancelled'), conclusion='cancelled')
        superseded = [unassigned(MAIN_MACOS, FLEET) if j['name'] == MAIN_MACOS else j for j in daemon_push()]
        self.add(superseded, event='push', workflow='daemon-ci', conclusion='failure')
        self.add(daemon_push(), event='push', workflow='daemon-ci')
        report = self.report()
        fleet = report['classes']['baseline']['fleet-mini:daemon']
        self.assertEqual(fleet, {'runs': 3, 'clean': 2, 'acquisition_losses': 0, 'wall_seconds': 210,
                                 'path_execution_seconds': 180, 'path_queue_seconds': 24,
                                 'longest_job_seconds': 160, 'fleet_mini_seconds': 470})
        hosted = report['classes']['baseline']['xcode-27:daemon']
        self.assertEqual((hosted['runs'], hosted['clean'], hosted['acquisition_losses'], hosted['wall_seconds'],
                          hosted['fleet_mini_seconds']), (2, 0, 1, None, 0))
        pushes = report['classes']['baseline']['main:daemon-ci']
        self.assertEqual((pushes['runs'], pushes['clean'], pushes['acquisition_losses'],
                          pushes['fleet_mini_seconds']), (2, 1, None, 400))
        self.assertEqual(report['fleet_mini_seconds'], {'baseline': 870})
        self.assertEqual([row[:2] for row in self.table],
                         [['cohort', 'class'], ['baseline', 'fleet-mini:daemon'], ['baseline', 'main:daemon-ci'],
                          ['baseline', 'xcode-27:daemon'], ['baseline', 'all']])
        self.assertEqual(self.table[1][2:], ['3', '2', '0', '210', '180', '24', '160', '470'])
        self.assertEqual(self.table[-1][-1], '870')

    def test_incomplete_runs_name_their_reason(self):
        jobs = daemon_pull_request()
        shard = 'daemon / linux (test, integration 2/3)'
        without_shard = [j for j in jobs if j['name'] != shard]
        two_scripts_shards = pull_request(*scripts_jobs()[:2])
        reversed_step = [dict(jobs[2]['steps'][0], completed_at=stamp(1))]
        both_pools = daemon_pull_request() + [job('app / apps (iOS)', 12, 20, 120, HOSTED)]
        cases = [
            (dict(jobs=jobs, run={'id': 99}), 'run/attempt identity mismatch'),
            (dict(jobs=changed(jobs, shard, run_id=99)), 'job belongs to another run or attempt'),
            (dict(jobs=changed(jobs, shard, run_attempt=3)), 'job belongs to another run or attempt'),
            (dict(jobs=jobs, total=len(jobs) + 1), 'job list is incomplete'),
            (dict(jobs=jobs + [job(shard, 12, 20, 100)]), 'job name repeats'),
            (dict(jobs=without_shard), 'gap in sharded jobs: daemon / linux .test, integration'),
            (dict(jobs=two_scripts_shards), 'gap in sharded jobs: scripts / lint and test'),
            (dict(jobs=changed(jobs, shard, completed_at=None)), 'missing UTC timestamp'),
            (dict(jobs=changed(jobs, shard, created_at=None)), 'missing UTC timestamp'),
            (dict(jobs=changed(jobs, shard, completed_at=stamp(1))), 'reversed job or step timestamps'),
            (dict(jobs=changed(jobs, jobs[2]['name'], steps=reversed_step)), 'reversed job or step timestamps'),
            (dict(jobs=changed(jobs, shard, created_at=stamp(21))), 'job starts before it was created'),
            (dict(jobs=jobs, created=3), 'job created before trigger'),
            (dict(jobs=both_pools), 'jobs ran on both macOS pools'),
            (dict(jobs=pull_request(*daemon_linux())), 'no macOS job ran'),
            (dict(jobs=jobs[1:]), 'missing PR selection or required gate'),
            (dict(jobs=jobs[:-1]), 'missing PR selection or required gate'),
            (dict(jobs=changed(jobs, 'required', conclusion='failure')), 'job did not succeed: required'),
            (dict(jobs=changed(jobs, 'select components', conclusion='failure')), 'job did not succeed: select'),
            (dict(jobs=changed(jobs, shard, completed_at=stamp(191))), 'required finished before another job'),
            (dict(jobs=jobs, conclusion='failure'), 'run is completed/failure'),
            (dict(jobs=jobs, event='schedule'), 'unsupported event'),
            (dict(jobs=daemon_push(), event='push', workflow='daemon-ci', run={'head_branch': 'topic'}),
             'push run is not on main'),
        ]
        for arguments, _ in cases:
            self.add(**arguments)
        report = self.report()
        for sample, (_, reason) in zip(report['samples'], cases):
            with self.subTest(reason=reason):
                self.assertFalse(sample['complete'])
                self.assertRegex(sample['error'], reason)

    def test_excluded_sample_stays_out_of_medians_but_in_the_fleet_total(self):
        self.add(daemon_pull_request(), sample={'excluded_reason': 'Actions incident'})
        report = self.report()
        self.assertFalse(report['samples'][0]['complete'])
        self.assertIsNone(report['classes']['baseline']['fleet-mini:daemon']['wall_seconds'])
        self.assertEqual(report['fleet_mini_seconds'], {'baseline': 150})

    def test_unmeasurable_fleet_time_leaves_the_total_unknown(self):
        self.add(daemon_pull_request())
        running = changed(daemon_pull_request(), CONVERGENCE, status='in_progress', completed_at=None, conclusion=None)
        self.add(running, status='in_progress', conclusion=None)
        report = self.report()
        self.assertEqual(report['classes']['baseline']['fleet-mini:daemon']['clean'], 1)
        self.assertEqual(report['fleet_mini_seconds'], {'baseline': None})

    def test_finished_job_with_a_stale_status_still_counts(self):
        self.add(changed(daemon_pull_request(), 'commit-messages / check', status='in_progress'))
        self.add(changed(daemon_pull_request(), 'commit-messages / check', conclusion=None))
        stale, unfinished = self.report()['samples']
        self.assertTrue(stale['complete'], stale.get('error'))
        self.assertEqual(unfinished['error'], 'unfinished job or step')

    def test_mixed_attempts_in_one_cohort_fail_before_any_api_call(self):
        rerun = {'triggered_at': stamp(0), 'trigger_source': 'recorded API rerun request'}
        self.add(daemon_pull_request())
        self.add(daemon_pull_request(), attempt=2, sample=rerun)
        result = self.run_tool()
        self.assertEqual(result.returncode, 1)
        self.assertIn('baseline cohort mixes attempt numbers', result.stderr)
        self.assertEqual((self.directory / 'calls').read_text(), '')
        self.samples[1]['cohort'] = 'candidate'
        self.assertEqual(sorted(self.report()['classes']), ['baseline', 'candidate'])

    def test_rerun_needs_its_own_recorded_trigger(self):
        source = 'recorded API rerun request'
        later = [dict(j, **{key: stamp(200 + (12 if j['name'] != 'required' else 182) + offset)
                            for offset, key in enumerate(('created_at', 'started_at', 'completed_at'))},
                      steps=[]) for j in daemon_pull_request()]
        cases = [({'triggered_at': stamp(200), 'trigger_source': source}, 100, None),
                 ({'triggered_at': stamp(200)}, 100, 'rerun requires a verified trigger source'),
                 ({'trigger_source': source}, 100, 'missing UTC timestamp'),
                 ({'triggered_at': stamp(99), 'trigger_source': source}, 100, 'trigger precedes run creation'),
                 ({'triggered_at': stamp(230), 'trigger_source': source}, 100, 'job created before trigger')]
        for sample, original, _ in cases:
            self.add(later, attempt=2, created=201, original_created=original, sample=sample)
        samples = self.report()['samples']
        self.assertEqual([s.get('error') for s in samples], [reason for _, _, reason in cases])
        self.assertEqual(samples[0]['wall_seconds'], 184)
        self.assertFalse(samples[0]['acquisition_loss'])

    def test_jobs_copied_into_a_partial_rerun_add_no_fleet_time(self):
        copied = changed(daemon_pull_request(), CONVERGENCE, created_at=stamp(212))
        rerun = job('scripts / Mac installer real-Swift matrix', 212, 220, 250, FLEET)
        self.add(copied + [rerun], attempt=2, created=201,
                 sample={'triggered_at': stamp(200), 'trigger_source': 'recorded API rerun request'})
        report = self.report()
        self.assertEqual(report['samples'][0]['error'], 'job starts before it was created')
        self.assertEqual(report['fleet_mini_seconds'], {'baseline': 30})


report = unittest.main(argv=['test-ci-run-durations'], exit=False, verbosity=1).result
sys.exit(0 if report.wasSuccessful() else 1)
PY
