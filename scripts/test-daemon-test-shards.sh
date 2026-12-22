#!/usr/bin/env bash
# Hermetic tests of compiled and run-event discovery, coverage accounting,
# and CI gates.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
python3 - "$ROOT" <<'PY'
from datetime import datetime, timedelta, timezone
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import textwrap
import time
import unittest
from unittest.mock import patch

# Fixture evidence belongs to synthetic runs, independent of the host CI run.
for variable in ('GITHUB_SHA', 'GITHUB_RUN_ID', 'GITHUB_RUN_ATTEMPT'):
    os.environ.pop(variable, None)

root = Path(sys.argv[1])
sys.dont_write_bytecode = True
path = root / 'scripts/daemon-test-shards.py'
spec = importlib.util.spec_from_file_location('shards', path)
shards = importlib.util.module_from_spec(spec)
spec.loader.exec_module(shards)
integration = 'module/internal/integration'
freesided = 'module/cmd/freesided'
store = 'module/internal/store'
engine = 'module/internal/engine'
publish = 'module/internal/publish'
inventory = {integration: ['ExampleThing', 'FuzzThing', 'TestA', 'TestNew'], 'module/rest': ['TestRest'],
             freesided: ['TestServe'], store: ['TestStore'], engine: ['TestEngine'],
             publish: ['TestPublish']}


def events(selected):
    result = []
    for package, names in selected.items():
        for name in names:
            result += [{'Package': package, 'Test': name, 'Action': 'run'},
                       {'Package': package, 'Test': name, 'Action': 'pass', 'Elapsed': 1}]
        result.append({'Package': package, 'Action': 'pass', 'Elapsed': 2})
    return result


# A `go` stand-in serving SHARD_FIXTURE's {package: families}: it lists the
# named packages (or all for ./...) and, with SHARD_EXECUTE=yes, runs the
# families a -run pattern selects in each named package. With
# SHARD_NO_LIST=yes it refuses compiled discovery, as a rest shard needs none.
# SHARD_LIST=fail makes discovery report a build failure the way go test
# -json does, and SHARD_LIST=incomplete drops each package's completion event.
FAKE_GO = '''#!/usr/bin/env python3
import json, os, sys
import re
import signal
data = json.load(open(os.environ['SHARD_FIXTURE']))
if sys.argv[1] == 'list':
    print('\\n'.join(data)); sys.exit(0)
if '-list' in sys.argv and os.environ.get('SHARD_NO_LIST') == 'yes': sys.exit(8)
if '-list' in sys.argv:
    if os.environ.get('SHARD_LIST') == 'fail':
        print(json.dumps({'ImportPath': 'p', 'Action': 'build-output', 'Output': 'a_test.go:3: undefined: thing\\n'}))
        sys.exit(1)
    for p, names in data.items():
        if './...' not in sys.argv and p not in sys.argv: continue
        for n in names: print(json.dumps({'Package': p, 'Action': 'output', 'Output': n+'\\n'}))
        if os.environ.get('SHARD_LIST') != 'incomplete': print(json.dumps({'Package': p, 'Action': 'pass'}))
    sys.exit(0)
if os.environ.get('SHARD_EXECUTE') == 'signal': os.kill(os.getpid(), signal.SIGTERM)
if os.environ.get('SHARD_EXECUTE') == 'filtered-fail':
    if '-run' in sys.argv: sys.exit(9)
elif os.environ.get('SHARD_EXECUTE') != 'yes': sys.exit(7)
selector = sys.argv[sys.argv.index('-run')+1] if '-run' in sys.argv else '.'
for p, names in data.items():
    if p not in sys.argv: continue
    for n in names:
        if not re.search(selector, n): continue
        for name in ([n, n+'/seed#0'] if n.startswith('Fuzz') else [n]):
            print(json.dumps({'Package': p, 'Test': name, 'Action': 'run'}))
            print(json.dumps({'Package': p, 'Test': name, 'Action': 'pass'}))
    print(json.dumps({'Package': p, 'Action': 'pass'}))
'''


def darwin_fixture():
    # Every declared darwin package, each with a family the selection leaves
    # out, beside packages the selection must never reach.
    data = {integration: ['TestA'], 'module/elsewhere': ['TestElsewhere'], store: ['TestStore'],
            engine: ['TestEngine']}
    for entry in shards.DARWIN_SELECTION:
        data['module/' + entry['package']] = (entry['families'] or ['TestWhole']) + ['TestUnlisted']
    return data

class Coverage(unittest.TestCase):
    def test_partition_exact_union_and_stable_new_removed_names(self):
        names = inventory[integration]
        bins = shards.partition(names, 2, {'TestA': 100, 'RemovedName': 500})
        self.assertEqual(sorted(sum(bins, [])), names)
        self.assertEqual(len(sum(bins, [])), len(set(sum(bins, []))))
        self.assertEqual(bins, shards.partition(list(reversed(names)), 2, {'TestA': 100}))
        self.assertIn('TestNew', sum(bins, []))
        for name in ['ExampleThing', 'FuzzThing']:
            self.assertIn(name, sum(bins, []))

    def test_bad_partitions_and_weights(self):
        for names, count, weights in [(['TestA'] * 2, 1, {}), (['TestA'], 2, {}), (['TestA'], 0, {}),
                                     (['TestA'], 1, {'TestA': 0}),
                                     (['TestA'], 1, {'TestA': True}),
                                     (['TestA'], 1, {'TestA': float('inf')})]:
            with self.subTest(names=names, count=count, weights=weights), self.assertRaises(ValueError):
                shards.partition(names, count, weights)
        with self.assertRaisesRegex(ValueError, 'empty or duplicate families'):
            shards.partition([], 1, {})
        with self.assertRaises(ValueError):
            shards.validate_partition(['TestA', 'TestB'], [['TestA'], ['TestA']])

    def test_weights_scale_family_costs_to_shard_wall_time(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            def write(name, records):
                file = directory / name
                file.write_text(''.join(json.dumps(r) + '\n' for r in records))
                return str(file)
            def done(test, elapsed, second=0, package=integration, action='pass'):
                return {'Time': f'2026-12-09T10:00:{second:02d}.5Z', 'Package': package, 'Test': test,
                        'Action': action, 'Elapsed': elapsed}
            first = write('first.jsonl', [
                {'Time': '2026-12-09T10:00:00.500000000Z', 'Package': integration, 'Action': 'start'},
                {'Package': integration, 'Test': 'TestA', 'Action': 'output', 'Output': 'ok\n', 'Elapsed': 9},
                done('TestA/x', 2), done('TestA/y', 3), done('TestA', 0),
                done('TestB/z', 0.5), done('TestB', 1),
                done('TestC/p/q', 4), done('TestC/p', 0), done('TestC', 0),
                done('TestD', 1.234), done('TestE', 0.766), done('TestZero', 0),
                done('TestRest', 3, 30, package='module/rest'),
                done(None, 20, 6)])
            second = write('second.jsonl', [done('ExampleThing', 0.004, action='skip')])
            command = [sys.executable, str(path), 'weights']
            result = subprocess.run(command + [first, second], capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            expected = {'ExampleThing': 0.01, 'TestA': 2.5, 'TestB': 0.5, 'TestC': 2.0, 'TestD': 0.62,
                        'TestE': 0.38, 'TestZero': 0.01}
            self.assertEqual(result.stdout, json.dumps(expected, indent=2, sort_keys=True) + '\n')
            shards.partition(list(expected), 2, json.loads(result.stdout))
            rest_only = write('rest.jsonl', [done('TestRest', 3, package='module/rest')])
            for inputs in ([first, first], [rest_only]):
                with self.subTest(inputs=inputs):
                    result = subprocess.run(command + inputs, capture_output=True, text=True)
                    self.assertEqual((result.returncode, result.stdout), (1, ''))

    def test_discovery_from_compiled_output(self):
        listing = []
        for package, names in inventory.items():
            listing += [{'Package': package, 'Action': 'output', 'Output': name + '\n'}
                        for name in names + ['BenchmarkNotDefault']]
            listing.append({'Package': package, 'Action': 'pass'})
        with patch.object(shards.subprocess, 'check_output', side_effect=[
            '\n'.join(inventory), '\n'.join(map(json.dumps, listing))
        ]) as child:
            self.assertEqual(shards.discover('go', root), inventory)
            self.assertEqual(child.call_args_list[1].args[0], ['go', 'test', '-json', '-list', '.', './...'])

    def test_integration_discovery_compiles_only_its_package(self):
        selected = {integration: inventory[integration]}
        listing = [{'Package': integration, 'Action': 'output', 'Output': name + '\n'}
                   for name in selected[integration]] + [{'Package': integration, 'Action': 'pass'}]
        with patch.object(shards.subprocess, 'check_output', side_effect=[
            '\n'.join(inventory), '\n'.join(map(json.dumps, listing))
        ]) as child:
            self.assertEqual(shards.discover('go', root, True), selected)
            self.assertEqual(child.call_args_list[1].args[0],
                             ['go', 'test', '-json', '-list', '.', integration])

    def test_discovery_rejects_missing_duplicate_malformed_and_failed(self):
        good = {'Package': integration, 'Action': 'output', 'Output': 'TestA\n'}
        done = {'Package': integration, 'Action': 'pass'}
        for listing in [[good, good, done],
                        [dict(good, Output='Test bad name\n'), done],
                        [dict(good, Package='unknown'), done]]:
            with self.subTest(listing=listing), patch.object(shards.subprocess, 'check_output',
                    side_effect=[integration, '\n'.join(map(json.dumps, listing))]), self.assertRaises(ValueError):
                shards.discover('go', root)
        build_fail = {'ImportPath': integration + ' [' + integration + '.test]', 'Action': 'build-fail'}
        with self.assertRaisesRegex(ValueError, 'compiled discovery failed'):
            shards.discovery_events([good, build_fail, done], [integration])
        with patch.object(shards.subprocess, 'check_output', return_value=integration + '\n' + integration), \
                self.assertRaises(ValueError):
            shards.discover('go', root)

    def test_run_inventory_matches_compiled_discovery(self):
        # Shapes from go1.26 test2json: a package with no test files skips
        # with no run event, one with test files but no tests passes with
        # none, a parallel test runs once beside its nested subtests, an
        # example without an output comment is neither listed nor run, and a
        # benchmark is listed but not run by default.
        notests, empty, full = 'module/notests', 'module/empty', 'module/full'
        packages = [notests, empty, full]
        linker = {'ImportPath': full + '.test', 'Action': 'build-output',
                  'Output': "ld: warning: object file (000000.o) was built for newer 'macOS' version (27.2) than being linked (27.0)\n"}
        listing = [linker, {'Package': notests, 'Action': 'skip'}] + [
            {'Package': full, 'Action': 'output', 'Output': n + '\n'}
            for n in ['TestParallel', 'TestSkip', 'BenchmarkThing', 'FuzzThing', 'Example_hello',
                      'ok  \tmodule/full\t0.1s']] + [
            {'Package': full, 'Action': 'pass'}, {'Package': empty, 'Action': 'pass'}]
        def step(action, name=None):
            return dict({'Package': full, 'Action': action}, **({'Test': name} if name else {}))
        run = [{'Package': p, 'Action': 'start'} for p in packages] + [
            linker, {'Package': notests, 'Action': 'skip'},
            step('run', 'TestParallel'), step('pause', 'TestParallel'),
            step('run', 'TestSkip'), step('skip', 'TestSkip'), step('cont', 'TestParallel'),
            step('run', 'TestParallel/outer'), step('run', 'TestParallel/outer/inner'),
            step('pause', 'TestParallel/outer/inner'), step('cont', 'TestParallel/outer/inner'),
            step('pass', 'TestParallel/outer/inner'), step('pass', 'TestParallel/outer'),
            step('pass', 'TestParallel'), step('run', 'FuzzThing'), step('run', 'FuzzThing/seed#0'),
            step('pass', 'FuzzThing/seed#0'), step('pass', 'FuzzThing'),
            step('run', 'Example_hello'), step('output', 'Example_hello'), step('pass', 'Example_hello'),
            step('pass'), {'Package': empty, 'Action': 'pass'}]
        derived = shards.run_inventory(run, packages)
        self.assertEqual(derived, shards.discovery_events(listing, packages))
        self.assertEqual(derived, {notests: [], empty: [],
                                   full: ['Example_hello', 'FuzzThing', 'TestParallel', 'TestSkip']})
        self.assertEqual(len(shards.account(run, derived)['cases']), 7)
        for bad in [run + [{'Package': 'module/foreign', 'Test': 'TestForeign', 'Action': 'run'}],
                    run + [step('run', 'BenchmarkThing')], run + [step('run', 'Test bad')],
                    run + [step('run', 'TestSkip')], run + [[]]]:
            with self.subTest(bad=bad[-1]), self.assertRaises(ValueError):
                shards.run_inventory(bad, packages)

    def test_execution_accounts_for_examples_fuzz_seeds_and_default_skips(self):
        data = events(inventory)
        data += [{'Package': integration, 'Test': 'FuzzThing/seed#0', 'Action': 'run'},
                 {'Package': integration, 'Test': 'FuzzThing/seed#0', 'Action': 'pass'}]
        for event in data:
            if event.get('Test') == 'TestNew' and event['Action'] == 'pass':
                event['Action'] = 'skip'
        report = shards.account(data, inventory)
        self.assertEqual(len(report['cases']), 10)
        self.assertEqual(next(c for c in report['cases'] if c['name'] == 'TestNew')['outcome'], 'skip')

    def test_execution_cannot_pass_with_missing_duplicate_foreign_or_failed_case(self):
        data = events(inventory)
        bad = [data[2:], data[:-1],
               data + [{'Package': 'foreign', 'Action': 'pass'}],
               data + [{'Package': integration, 'Test': 'TestForeign', 'Action': 'run'}]]
        failure = [dict(e, Action='fail') if e.get('Test') == 'TestA' and e['Action'] == 'pass' else e for e in data]
        bad.append(failure)
        for attempt in bad:
            with self.subTest(attempt=attempt), self.assertRaises(ValueError):
                shards.account(attempt, inventory)
        test_a = {'Package': integration, 'Test': 'TestA'}
        with self.assertRaisesRegex(ValueError, 'duplicate test outcome'):
            shards.account(data + [dict(test_a, Action='pass')], inventory)
        with self.assertRaisesRegex(ValueError, 'missing, duplicate, or incomplete'):
            shards.account(data + [dict(test_a, Action='run')], inventory)
        with self.assertRaisesRegex(ValueError, 'test build failed'):
            shards.account([{'ImportPath': integration + '.test', 'Action': 'build-fail'}] + data, inventory)

    def test_gate_requires_every_named_dependency_success(self):
        expected = ['build', 'tests']
        shards.gate({k: {'result': 'success'} for k in expected}, expected)
        for result in ['failure', 'skipped']:
            with self.subTest(result=result), self.assertRaises(ValueError):
                shards.gate({'build': {'result': 'success'}, 'tests': {'result': result}}, expected)
        for needs in [{'build': {'result': 'success'}},
                      {k: {'result': 'success'} for k in expected + ['unexpected']}]:
            with self.subTest(needs=needs), self.assertRaises(ValueError):
                shards.gate(needs, expected)
        # The other event's child must be present and skipped: a PR gate
        # names the push-only job, a push gate names the PR-only job.
        shards.gate({'tests': {'result': 'success'}, 'main': {'result': 'skipped'}}, ['tests'], ['main'])
        for needs in [{'tests': {'result': 'success'}},
                      {'tests': {'result': 'success'}, 'main': {'result': 'success'}},
                      {'tests': {'result': 'success'}, 'main': {'result': 'failure'}},
                      {'tests': {'result': 'skipped'}, 'main': {'result': 'skipped'}},
                      {'tests': {'result': 'success'}, 'main': 'skipped'}]:
            with self.subTest(needs=needs), self.assertRaises(ValueError):
                shards.gate(needs, ['tests'], ['main'])
        with self.assertRaises(ValueError):
            shards.gate({'tests': {'result': 'success'}}, ['tests'], ['tests'])

    def test_workflow_wires_complete_matrices_and_tested_gate_predicate(self):
        workflow = (root / '.github/workflows/daemon-ci.yml').read_text()
        jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)', workflow, re.M | re.S))
        rows = r'- \{kind: (\w+), index: (\d+), count: (\d+)\}'
        for platform in ['linux', 'macos']:
            gate = jobs[platform]
            needs = re.search(r'^    needs: \[(.*?)\]', gate, re.M).group(1).split(', ')
            self.assertEqual(set(needs), ({'linux-build', 'linux-lint', 'linux-tests'} if platform == 'linux'
                                         else {'macos-tests', 'macos-main'}))
            if platform == 'linux':
                self.assertIn('    if: always()\n', gate)
            else:
                self.assertIn("    if: always() && (github.event_name == 'push' || !inputs.darwin_in_convergence)\n",
                              gate)
            self.assertIn('toJSON(needs)', gate)
            self.assertIn('daemon-test-shards.py gate', gate)
            self.assertIn('runs-on: ubuntu-latest', gate)
            tests = jobs[platform + '-tests']
            self.assertIn('fail-fast: false', tests)
            self.assertIn('fetch-depth: 2', tests)
            self.assertIn('bash scripts/check.sh daemon test', tests)
            # A PR's macOS job runs the declared darwin selection; the full
            # rest shard runs there only after the merge, in macos-main.
            single = ([('rest', '1', '1'), ('freesided', '1', '1'), ('store', '1', '1'),
                       ('engine', '1', '1'), ('publish', '1', '1')] if platform == 'linux'
                      else [('darwin', '1', '1')])
            self.assertEqual([r for r in re.findall(rows, tests) if r[0] != 'integration'], single)
            self.assertIn('DAEMON_TEST_INTEGRATION_SHARDS: 3', tests)
            # Evidence from any attempt is safe to read only after the gate
            # has required every child's current result to succeed, and only
            # because a successful shard always uploads its own attempt.
            self.assertIn('          pattern: daemon-' + platform + '-*-${{ github.run_id }}-*\n', gate)
            self.assertLess(gate.index('daemon-test-shards.py gate'), gate.index('actions/download-artifact'))
            upload = re.search(r'^      - name: Upload test evidence\n(.*?)(?=^      - |\Z)', tests, re.M | re.S).group(1)
            self.assertIn('        if: always()\n', upload)
            self.assertIn('          if-no-files-found: error\n', upload)
            self.assertIn('          name: daemon-' + platform + '-${{ matrix.kind }}-${{ matrix.index }}-'
                          '${{ github.run_id }}-${{ github.run_attempt }}\n', upload)
            self.assertNotIn('go-build-${{ runner.os }}-${{ matrix.index }}', tests)
        # Linux runs the rest shard and every integration shard on both events.
        linux = jobs['linux-tests']
        integration_rows = [(int(i), int(n)) for kind, i, n in re.findall(rows, linux) if kind == 'integration']
        self.assertEqual(integration_rows, [(i, 3) for i in range(1, 4)])
        self.assertIn('--expected linux-build linux-lint linux-tests\n', jobs['linux'])
        # Lint runs beside build and vet. Its cache key never falls back across
        # salts (#2127), only a main push saves it, and it writes no build cache.
        lint, build = jobs['linux-lint'], jobs['linux-build']
        self.assertIn('golangci/golangci-lint-action@v8', lint)
        self.assertRegex(lint, r'key: daemon-lint-v1-.*-\$\{\{ github.sha \}\}\n')
        self.assertEqual(lint.count('-${{ env.GOFLAGS }}-'), 2)
        self.assertIn('      GOFLAGS: -trimpath\n', lint)
        self.assertIn("      - name: Save golangci-lint cache\n        if: github.event_name == 'push'\n", lint)
        self.assertEqual(lint.count('actions/cache/save'), 1)
        self.assertNotIn('golangci-lint', build)
        self.assertNotIn('GOLANGCI_LINT_VERSION', build)
        self.assertIn('run: bash scripts/check.sh daemon build vet\n', build)
        build_step_list = re.findall(r'^      - name: (.*?)\n(.*?)(?=^      - |\Z)', build, re.M | re.S)
        build_titles = [title for title, _ in build_step_list]
        build_steps = dict(build_step_list)
        warm_lint = 'Warm test-package export data for lint'
        self.assertEqual(build_titles.count(warm_lint), 1)
        self.assertEqual(build_steps[warm_lint],
                         "        if: github.event_name == 'push'\n"
                         '        working-directory: daemon\n'
                         '        run: go list -trimpath -pgo=off -buildvcs=false -export -compiled -test -deps ./... >/dev/null\n')
        self.assertLess(build_titles.index('build, vet (scripts/check.sh)'), build_titles.index(warm_lint))
        self.assertLess(build_titles.index(warm_lint), build_titles.index('Record static-job cache size'))
        self.assertIn('daemon-test-shards.py verify evidence/*/execution.json', jobs['linux'])
        self.assertNotIn("github.event_name != 'push'", linux)
        namespace = "${{ matrix.kind == 'integration' && 'integration' || 'rest' }}-${{ hashFiles('daemon/go.sum') }}-"
        self.assertEqual(linux.count(namespace), 2)
        self.assertNotIn('${{ matrix.kind }}-${{ hashFiles', linux)
        linux_steps = dict(re.findall(r'^      - name: (.*?)\n(.*?)(?=^      - |\Z)', linux, re.M | re.S))
        compile_own = 'Compile the freesided, store, engine, and publish test binaries for the saved cache'
        self.assertEqual(linux_steps[compile_own],
                         "        if: github.event_name == 'push' && matrix.kind == 'rest'\n"
                         '        working-directory: daemon\n'
                         "        run: go test -trimpath -count=1 -run '^$' "
                         './cmd/freesided ./internal/store ./internal/engine ./internal/publish\n')
        titles = list(linux_steps)
        self.assertLess(titles.index('test (scripts/check.sh)'), titles.index(compile_own))
        self.assertLess(titles.index(compile_own), titles.index("Trim the build cache to this job's outputs"))
        # macOS: a PR runs the darwin selection alone, restores the rest
        # namespace, and saves no cache; a push to main runs the full rest
        # shard and the three integration shards in one job, warms the cache
        # with every test binary, and is the only macOS cache writer.
        macos_tests = jobs['macos-tests']
        self.assertEqual(re.findall(rows, macos_tests), [('darwin', '1', '1')])
        self.assertRegex(macos_tests, r'key: daemon-build-v2-.*-rest-.*\$\{\{ github.sha \}\}\n')
        self.assertNotIn('${{ matrix.kind }}-${{ hashFiles', macos_tests)
        self.assertIn("    if: github.event_name != 'push' && !inputs.darwin_in_convergence\n", macos_tests)
        self.assertIn('bash scripts/check.sh daemon build', macos_tests)
        self.assertIn("    runs-on: ${{ inputs.macos_runner || 'xcode-27' }}\n", macos_tests)
        self.assertNotIn('actions/cache/save', macos_tests)
        daemon_call = re.search(r'^  workflow_call:\n(.*?)(?=^\S|\Z)', workflow, re.M | re.S).group(1)
        daemon_darwin_input = re.search(r'^      darwin_in_convergence:\n(.*?)(?=^      \S|\Z)',
                                        daemon_call, re.M | re.S).group(1)
        self.assertIn('        type: boolean\n', daemon_darwin_input)
        self.assertIn('        default: false\n', daemon_darwin_input)
        wait = jobs['macos-main-wait']
        self.assertIn('    name: macos-main queue wait\n', wait)
        wait_name = re.search(r'^    name: (.+)$', wait, re.M).group(1)
        self.assertIsNone(re.match(r'^(linux|macos) \(', wait_name))
        self.assertIn('    runs-on: ubuntu-latest\n', wait)
        self.assertIn("    if: github.event_name == 'push'\n", wait)
        self.assertIn('    timeout-minutes: 35\n', wait)
        self.assertIn('    permissions:\n      contents: read\n      actions: read\n', wait)
        self.assertNotIn('actions: read', workflow.split('\njobs:\n', 1)[0])
        self.assertNotIn('actions/checkout', wait)
        self.assertNotIn('actions/cache/save', wait)
        for env_default in (
            'SETTLE_SECONDS: "180"',
            'POLL_SECONDS: "60"',
            'QUIET_POLLS: "2"',
            'MAX_WAIT_SECONDS: "1500"',
            'ACTIVE_WINDOW_SECONDS: "3600"',
        ):
            self.assertIn('          ' + env_default + '\n', wait)
        for linux_job in ('linux-build', 'linux-lint', 'linux-tests', 'linux'):
            self.assertNotIn('macos-main-wait', jobs[linux_job], linux_job)
        main = jobs['macos-main']
        self.assertIn("    if: github.event_name == 'push'\n", main)
        self.assertIn('    needs: [macos-main-wait]\n', main)
        self.assertIn('    runs-on: fleet-mini\n', main)
        self.assertIn('fetch-depth: 2', main)
        self.assertLess(main.index("go test -trimpath -count=1 -run '^$' ./..."), main.index('bash scripts/check.sh daemon test'))
        # The cache this job saves is the one the PR darwin shard and the
        # convergence job restore, so it runs their build too.
        self.assertLess(main.index('run: bash scripts/check.sh daemon build\n'),
                        main.index("go test -trimpath -count=1 -run '^$' ./..."))
        shard_steps = re.findall(r'DAEMON_TEST_SHARD_KIND: (\w+)\n *DAEMON_TEST_SHARD_INDEX: (\d+)\n'
                                 r' *DAEMON_TEST_SHARD_COUNT: (\d+)\n *DAEMON_TEST_INTEGRATION_SHARDS: (\d+)\n'
                                 r' *DAEMON_TEST_EVIDENCE_DIR: \$\{\{ github.workspace \}\}/evidence/([\w-]+)\n'
                                 r' *run: bash scripts/check.sh daemon test\n', main)
        self.assertEqual(shard_steps, [('rest', '1', '1', '3', 'rest'), ('freesided', '1', '1', '3', 'freesided'),
                                       ('store', '1', '1', '3', 'store'), ('engine', '1', '1', '3', 'engine'),
                                       ('publish', '1', '1', '3', 'publish')] +
                         [('integration', str(i), '3', '3', f'integration-{i}') for i in range(1, 4)])
        self.assertEqual(main.count('bash scripts/check.sh daemon test'), 8)
        main_steps = dict(re.findall(r'^      - name: (.*?)\n(.*?)(?=^      - |\Z)', main, re.M | re.S))
        self.assertIn('        id: compile\n', main_steps['Compile every test binary'])
        keep_going = "        if: ${{ !cancelled() && steps.compile.outcome == 'success' }}\n"
        shard_titles = [title for title in main_steps if title.startswith('test, ')]
        self.assertEqual(len(shard_titles), 8)
        self.assertNotIn('        if:', main_steps[shard_titles[0]])
        for title in shard_titles[1:]:
            self.assertIn(keep_going, main_steps[title])
        self.assertIn('for shard in rest freesided store engine publish integration-1 integration-2 integration-3; do\n', main)
        self.assertIn('metadata --evidence-dir "evidence/$shard"', main)
        upload = re.search(r'^      - name: Upload test evidence\n(.*?)(?=^      - )', main, re.M | re.S).group(1)
        self.assertIn('        if: always()\n', upload)
        self.assertIn('          if-no-files-found: error\n', upload)
        self.assertIn('          name: daemon-macos-main-${{ github.run_id }}-${{ github.run_attempt }}\n', upload)
        self.assertIn("        if: github.event_name == 'push'\n        uses: actions/cache/save@v4", main)
        self.assertRegex(main, r'key: daemon-build-v2-.*-rest-.*\$\{\{ github.sha \}\}\n')
        # Each main-push cache writer trims the restored cache to the entries
        # its own run used before saving, so a saved entry holds the tree's
        # outputs rather than a rolling history. Jobs that save nothing trim
        # nothing: there it would only cost time.
        backdate = 'Back-date restored build cache mtimes'
        backdate_run = (
            '        env:\n'
            '          GOCACHE_DIR: ${{ steps.go-cache.outputs.build }}\n'
            '          JOB_START: ${{ steps.go-cache.outputs.start }}\n'
            '        run: |\n'
            "          python3 -I - <<'PY'\n"
            '          import os\n'
            '\n'
            '          cache_dir = os.environ["GOCACHE_DIR"]\n'
            '          target = int(os.environ["JOB_START"]) - 7200\n'
            '          if os.path.isdir(cache_dir):\n'
            '              with os.scandir(cache_dir) as buckets:\n'
            '                  for bucket in buckets:\n'
            '                      if not bucket.is_dir(follow_symlinks=False):\n'
            '                          continue\n'
            '                      try:\n'
            '                          with os.scandir(bucket.path) as entries:\n'
            '                              for entry in entries:\n'
            '                                  try:\n'
            '                                      os.utime(entry.path, (target, target), follow_symlinks=False)\n'
            '                                  except FileNotFoundError:\n'
            '                                      pass\n'
            '                      except FileNotFoundError:\n'
            '                          pass\n'
            '          PY\n')
        trim = "Trim the build cache to this job's outputs"
        trim_run = (
            '        env:\n'
            '          GOCACHE_DIR: ${{ steps.go-cache.outputs.build }}\n'
            '          JOB_START: ${{ steps.go-cache.outputs.start }}\n'
            '        run: |\n'
            '          # Go bumps an entry\'s mtime when it uses one at least an hour old,\n'
            '          # so everything this job compiled or read is newer than an hour\n'
            '          # before it started; the rest is history from earlier pushes.\n'
            '          age=$(( ($(date +%s) - JOB_START) / 60 + 61 ))\n'
            '          find "$GOCACHE_DIR" -mindepth 2 -maxdepth 2 -mmin +"$age" -exec rm -rf {} +\n'
            '          du -sk "$GOCACHE_DIR" >evidence/cache-trimmed.txt\n')
        push = "github.event_name == 'push'"
        for name, first_go, record, upload, if_push in [
                ('linux-build', 'build, vet (scripts/check.sh)', 'Record static-job cache size',
                 'Upload static-job evidence', push),
                ('linux-tests', 'test (scripts/check.sh)', 'Record cache size after tests',
                 'Upload test evidence',
                 push + " && matrix.index == 1 && (matrix.kind == 'rest' || matrix.kind == 'integration')"),
                ('macos-main', 'build (scripts/check.sh)', 'Record cache size after tests',
                 'Upload test evidence', push)]:
            steps = re.findall(r'^      - (.*?)\n(.*?)(?=^      - |\Z)', jobs[name], re.M | re.S)
            titles = [title.removeprefix('name: ') for title, _ in steps]
            bodies = dict(zip(titles, (body for _, body in steps)))
            self.assertEqual(titles.count(backdate), 1, name)
            self.assertEqual(titles.index('Cache Go build output') + 1, titles.index(backdate), name)
            self.assertLess(titles.index(backdate), titles.index(first_go), name)
            self.assertEqual(bodies[backdate], '        if: ' + if_push + '\n' + backdate_run, name)
            self.assertEqual(titles.count(trim), 1, name)
            self.assertLess(titles.index(record), titles.index(trim), name)
            self.assertLess(titles.index(trim), titles.index(upload), name)
            self.assertLess(titles.index(upload), titles.index('Save Go build output'), name)
            self.assertEqual(bodies[trim], '        if: ' + if_push + '\n' + trim_run, name)
            self.assertIn('        if: ' + if_push + '\n', bodies['Save Go build output'], name)
            self.assertIn('echo "start=$(date +%s)" >>"$GITHUB_OUTPUT"', bodies['Resolve Go cache paths'], name)
        self.assertNotIn(backdate, macos_tests)
        self.assertNotIn(backdate, lint)
        self.assertNotIn(trim, macos_tests)
        gate = jobs['macos']
        self.assertIn("EXPECTED: ${{ github.event_name == 'push' && 'macos-main' || 'macos-tests' }}", gate)
        self.assertIn("SKIPPED: ${{ github.event_name == 'push' && 'macos-tests' || 'macos-main' }}", gate)
        self.assertIn('gate --needs "$NEEDS" --expected "$EXPECTED" --skipped "$SKIPPED"', gate)
        self.assertIn("SHARDS: ${{ github.event_name == 'push' && 'all' || 'darwin' }}", gate)
        self.assertIn('find evidence -name execution.json -print0 | xargs -0 python3 scripts/daemon-test-shards.py '
                      'verify --shards "$SHARDS"', gate)
        self.assertIn('  workflow_call:', workflow)
        self.assertNotIn('race', workflow)
        caller = (root / '.github/workflows/pull-request.yml').read_text()
        caller_jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)',
                                      caller.split('\njobs:\n', 1)[1], re.M | re.S))
        self.assertNotIn('actions: read', caller.split('\njobs:\n', 1)[0])
        self.assertIn('    permissions:\n      contents: read\n      actions: read\n', caller_jobs['daemon'])
        selector = re.search(r'          select_component daemon (.*?)(?=\n          select_component)',
                             caller, re.S).group(1)
        for helper in ('scripts/daemon-test-shards.py', 'scripts/daemon-test-shards.json'):
            self.assertIn(helper, selector)
            self.assertIn('      - "' + helper + '"', workflow)
        app_selector = re.search(r'          select_component app (.*?)(?=\n          select_component)',
                                 caller, re.S).group(1)
        convergence_selector = re.search(
            r'          select_component convergence (.*?)(?=\n          select_component)', caller, re.S).group(1)
        app_push = (root / '.github/workflows/app-ci.yml').read_text()
        for helper in ('scripts/swift-build-warm.sh', 'scripts/swift-build-times.py',
                       'scripts/swift-fixed-env.sh'):
            self.assertIn(helper, app_selector)
            self.assertIn(helper, convergence_selector)
            self.assertIn('      - "' + helper + '"', app_push)
        self.assertIn('scripts/run-ephemeral-client.sh', convergence_selector)
        # The PR's macOS Swift tests run in the convergence job when app is
        # selected; app-ci.yml itself requests no macOS job on push and no
        # macOS test job at all, so a PR asks for three macOS jobs, not five.
        self.assertIn("    with:\n      app_tests: ${{ needs.select.outputs.app == 'true' }}\n"
                      "      daemon_darwin: ${{ needs.select.outputs.darwin_in_convergence == 'true' }}\n", caller)
        self.assertIn("    uses: ./.github/workflows/daemon-ci.yml\n"
                      "    with:\n      darwin_in_convergence: ${{ needs.select.outputs.darwin_in_convergence == 'true' }}\n",
                      caller)
        self.assertIn("      darwin_in_convergence: ${{ steps.select.outputs.darwin_in_convergence }}\n", caller)
        convergence = (root / '.github/workflows/convergence-ci.yml').read_text()
        no_debug_info = '-debug-info-format none'
        swift_build_cache = ("          path: app/.build\n"
                             "          key: swift-build-v3-${{ runner.os }}-${{ runner.arch }}-"
                             "${{ steps.swift-key.outputs.image }}-${{ steps.swift-key.outputs.xcode }}-"
                             "${{ steps.swift-key.outputs.toolchain }}-"
                             "${{ steps.swift-key.outputs.tree }}\n")
        self.assertIn('    inputs:\n      app_tests:\n', convergence)
        conv_call = re.search(r'^  workflow_call:\n(.*?)(?=^\S|\Z)', convergence, re.M | re.S).group(1)
        conv_darwin_input = re.search(r'^      daemon_darwin:\n(.*?)(?=^      \S|\Z)',
                                      conv_call, re.M | re.S).group(1)
        self.assertIn('        type: boolean\n', conv_darwin_input)
        self.assertIn('        default: false\n', conv_darwin_input)
        self.assertNotIn('\n  push:', convergence)
        self.assertNotIn('actions/cache/save', convergence)
        self.assertNotIn(trim, convergence)
        self.assertIn("CONVERGENCE_ALL_TESTS: ${{ inputs.app_tests && '1' || '' }}", convergence)
        self.assertIn('-rest-${{ hashFiles', convergence)
        # The swift-format gate (#3292) starts in the background before the
        # pass and is collected after it, even when the pass failed, and
        # its drift check never formats a file under app/: it formats a
        # copy under $RUNNER_TEMP, so the build's sources keep their times.
        def step(name):
            return re.search(r'^      - name: ' + re.escape(name) + r'\n(.*?)(?=^      (?:- |#)|\Z)',
                             convergence, re.M | re.S).group(1)
        start, collect = step('Start the swift-format gate'), step('Collect the swift-format gate')
        self.assertIn('        id: format-gate\n        if: inputs.app_tests\n', start)
        self.assertIn(") >\"$gate/log\" 2>&1 </dev/null &\n", start)
        self.assertIn('bash scripts/check.sh app format || status=1\n', start)
        self.assertIn('-C "$gate/$copy"', start)
        self.assertIn('(cd "$gate/formatted" && xcrun swift-format format --in-place', start)
        self.assertIn('git -C "$gate" diff --no-index --exit-code source formatted\n', start)
        self.assertEqual(convergence.count('format --in-place'), 1)
        self.assertIn("        if: ${{ !cancelled() && steps.format-gate.outcome == 'success' }}\n", collect)
        self.assertIn('exit "$(cat "$gate/status")"\n', collect)
        self.assertNotIn('continue-on-error', collect)
        self.assertLess(convergence.index('- name: Verify pinned swift-format version\n'),
                        convergence.index('- name: Start the swift-format gate\n'))
        self.assertLess(convergence.index('- name: Start the swift-format gate\n'),
                        convergence.index('- name: Run the convergence pass'))
        self.assertLess(convergence.index('- name: Run the convergence pass'),
                        convergence.index('- name: Collect the swift-format gate\n'))
        swift_build = re.search(r'^      - name: Restore the Swift build\n(.*?)(?=^      (?:- |#))',
                                convergence, re.M | re.S).group(1)
        self.assertIn('        id: swift-build\n        uses: actions/cache/restore@v4\n', swift_build)
        self.assertIn(swift_build_cache, swift_build)
        exact_key = re.search(r'^          key: (.*)\n', swift_build, re.M).group(1)
        self.assertTrue(exact_key.endswith('-${{ steps.swift-key.outputs.tree }}'))
        self.assertIn('          restore-keys: ' + exact_key[:-len('${{ steps.swift-key.outputs.tree }}')] + '\n',
                      swift_build)
        prepare = re.search(r'^      - name: Prepare the restored Swift build\n(.*?)(?=^      (?:- |#))',
                            convergence, re.M | re.S).group(1)
        self.assertIn("        if: steps.swift-build.outputs.cache-matched-key != '' && "
                      "(steps.swift-build.outputs.cache-hit != 'true' || inputs.app_tests)\n", prepare)
        self.assertIn('bash scripts/swift-build-warm.sh restore app || status=$?\n', prepare)
        self.assertIn('if [ "$status" -eq 3 ]; then rm -rf app/.build; '
                      'elif [ "$status" -ne 0 ]; then exit "$status"; fi\n', prepare)
        self.assertLess(convergence.index('- name: Restore the Swift build\n'),
                        convergence.index('- name: Prepare the restored Swift build\n'))
        self.assertLess(convergence.index('- name: Prepare the restored Swift build\n'),
                        convergence.index('- name: Run the convergence pass'))
        self.assertIn("          CONVERGENCE_FIXED_SWIFT_ENV: '1'\n", convergence)
        self.assertIn("CONVERGENCE_SKIP_BUILD: ${{ steps.swift-build.outputs.cache-hit == 'true' && "
                      "!inputs.app_tests && '1' || '' }}", convergence)
        skip = re.search(r"CONVERGENCE_SKIP_BUILD: \$\{\{ (.*?) && '1' \|\| '' \}\}",
                         step('Run the convergence pass (scripts/check.sh)')).group(1)
        prepare_if = re.search(r'^        if: (.+)$', prepare, re.M).group(1)
        for hit, matched, app_tests, should_skip, should_prepare in (
            ('true', 'exact', False, True, False),
            ('true', 'exact', True, False, True),
            ('false', 'prefix', False, False, True),
            ('false', 'prefix', True, False, True),
            ('', '', False, False, False),
            ('', '', True, False, False),
        ):
            conditions = {
                "steps.swift-build.outputs.cache-hit == 'true'": hit == 'true',
                "steps.swift-build.outputs.cache-hit != 'true'": hit != 'true',
                "steps.swift-build.outputs.cache-matched-key != ''": bool(matched),
                "!inputs.app_tests": not app_tests,
                "inputs.app_tests": app_tests,
            }
            def decision(expression):
                return all(any(conditions[part] for part in term.strip('()').split(' || '))
                           for term in expression.split(' && '))
            self.assertEqual(decision(skip), should_skip)
            self.assertEqual(decision(prepare_if), should_prepare)
        self.assertLess(convergence.index('- name: Restore the Swift build\n'),
                        convergence.index('- name: Run the convergence pass'))
        app = (root / '.github/workflows/app-ci.yml').read_text()
        app_jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)', app, re.M | re.S))
        self.assertEqual({name for name, body in app_jobs.items()
                          if re.search(r'runs-on: (?:macos|xcode|fleet-mini|\$\{\{ inputs\.macos_runner)', body)},
                         {'apps', 'apps-mac', 'swift-build-cache'})
        for job in (app_jobs['apps'], app_jobs['apps-mac']):
            self.assertIn("    if: github.event_name != 'push'\n", job)
            self.assertNotIn('swift test', job)
        mini = app_jobs['swift-build-cache']
        self.assertIn("    if: github.event_name == 'push'\n", mini)
        scheduled = (root / '.github/workflows/swift-build-cache.yml').read_text()
        header, hosted = scheduled.split('\njobs:\n')
        self.assertEqual(header.split('\non:\n')[1],
                         "  schedule:\n    - cron: '17 */4 * * *'\n\n"
                         "permissions:\n  contents: read\n\n"
                         "concurrency:\n  group: hosted-swift-build-cache\n  cancel-in-progress: false\n")
        self.assertNotIn('hosted-swift-build-cache', app)
        self.assertEqual(re.findall(r'^  (\S+):', hosted, re.M), ['swift-build-cache'])
        self.assertIn("    if: github.event_name == 'schedule' && github.ref == 'refs/heads/main'\n", hosted)
        self.assertIn('    timeout-minutes: 45\n', hosted)
        self.assertEqual(hosted.count('actions/cache/save'), 1)
        self.assertNotIn('actions/cache@', hosted)
        for writer in (mini, hosted):
            titles = ['actions/checkout@v4', 'Turn Spotlight off', 'Resolve the Swift build key',
                      'Look up the Swift build', 'Build app/ with its tests']
            positions = [writer.index(title) for title in titles]
            self.assertEqual(positions, sorted(positions))
            lookup = re.search(r'^      - name: Look up the Swift build\n(.*?)(?=^      (?:- |#))',
                               writer, re.M | re.S).group(1)
            self.assertIn('        id: swift-build\n        uses: actions/cache/restore@v4\n', lookup)
            self.assertIn(swift_build_cache + '          lookup-only: true\n', lookup)
            self.assertNotIn('restore-keys', lookup)
            self.assertIn("        if: steps.swift-build.outputs.cache-hit != 'true'\n"
                          "        working-directory: app\n"
                          "        run: bash ../scripts/swift-fixed-env.sh swift build "
                          "--only-use-versions-from-resolved-file --build-tests " + no_debug_info + "\n", writer)
            self.assertIn("        if: steps.swift-build.outputs.cache-hit != 'true'\n"
                          "        uses: actions/cache/save@v4\n        with:\n          path: app/.build\n"
                          "          key: ${{ steps.swift-build.outputs.cache-primary-key }}\n", writer)
            record_times = ("      - name: Record the source file times\n"
                            "        if: steps.swift-build.outputs.cache-hit != 'true'\n"
                            "        run: bash scripts/swift-build-warm.sh save app\n")
            self.assertIn(record_times, writer)
            self.assertLess(writer.index('- name: Build app/ with its tests\n'), writer.index(record_times))
            self.assertLess(writer.index(record_times), writer.index('- name: Save the Swift build\n'))
        key_steps = [re.search(r'^      - name: Resolve the Swift build key\n(.*?)(?=^      (?:- |#))',
                               job, re.M | re.S).group(0) for job in (convergence, mini, hosted)]
        self.assertEqual(key_steps, [key_steps[0]] * 3)
        self.assertIn('        id: swift-key\n', key_steps[0])
        pr_runner = "${{ inputs.macos_runner || 'xcode-27' }}"
        pr_dev_dir = "${{ (inputs.macos_runner || 'xcode-27') == 'fleet-mini' && '/Applications/Xcode.app' || '/Applications/Xcode_27.2.app' }}"
        self.assertEqual([re.search(r'^    runs-on: (.+)$', job, re.M).group(1)
                          for job in (convergence, mini, hosted, app_jobs['apps'], app_jobs['apps-mac'])],
                         [pr_runner, 'fleet-mini', 'xcode-27', pr_runner, pr_runner])
        self.assertEqual([re.search(r'^      DEVELOPER_DIR: (.+)$', job, re.M).group(1)
                          for job in (convergence, mini, hosted, app_jobs['apps'], app_jobs['apps-mac'])],
                         [pr_dev_dir, '/Applications/Xcode.app', '/Applications/Xcode_27.2.app', pr_dev_dir, pr_dev_dir])
        for job in (convergence, mini, hosted):
            spotlight = re.search(r'^      - name: Turn Spotlight off\n(.*?)(?=^      (?:- |#))',
                                  job, re.M | re.S).group(1)
            self.assertIn("        if: runner.environment != 'self-hosted'\n", spotlight)
            self.assertIn('        run: sudo mdutil -a -i off\n', spotlight)
        hosted_guard = "runner.environment != 'self-hosted' && steps.swift-build.outputs.cache-hit != 'true'"
        hosted_steps = ['Look up the Swift build', 'Restore the SwiftPM mirror',
                        "Link the SwiftPM mirror into SwiftPM's cache", 'Build app/ with its tests']
        positions = [hosted.index('- name: ' + title) for title in hosted_steps]
        self.assertEqual(positions, sorted(positions))
        self.assertIn('        if: ' + hosted_guard + '\n', hosted[positions[1]:positions[2]])
        self.assertIn('ln -s "$PWD/.swiftpm-mirror" ~/Library/Caches/org.swift.swiftpm/repositories\n',
                      hosted[positions[2]:positions[3]])
        convergence_mirror_if = ("runner.environment != 'self-hosted' && "
                                 "(steps.swift-build.outputs.cache-hit != 'true' || inputs.app_tests)")
        for job, mirror_if in ((convergence, convergence_mirror_if),
                               (hosted, hosted_guard),
                               (app_jobs['apps'], "runner.environment != 'self-hosted'"),
                               (app_jobs['apps-mac'], "runner.environment != 'self-hosted'")):
            link = re.search(r'^      - name: Link the SwiftPM mirror into SwiftPM\'s cache\n(.*?)(?=^      (?:- |#))',
                             job, re.M | re.S).group(1)
            self.assertIn(f"        if: {mirror_if}\n", link)
        self.assertIn("          FREESIDE_SCREENSHOT_OUTPUT: ${{ runner.temp }}/freeside-screenshot-regressions\n",
                      step('Run the convergence pass (scripts/check.sh)'))
        self.assertIn("          path: ${{ runner.temp }}/freeside-screenshot-regressions\n",
                      step('Upload screenshot mismatch renders'))
        # The writer's build is the bundle run-convergence.sh runs with
        # --skip-build, so the script's `swift test` arguments stay pinned:
        # a build flag added there needs the same flag in the writer's
        # build and a swift-build-vN prefix bump, or a hit would run a
        # bundle built without it. CI builds without debug info (#3292):
        # the convergence pass sets CONVERGENCE_NO_DEBUG_INFO, check.sh maps
        # it to --no-debug-info, and the script adds the writer's flag to
        # every swift command.
        # A verification slot adds --disable-sandbox under APP_MACVERIFY,
        # which no workflow sets, so CI's arguments stay the pinned flag.
        runner = (root / 'scripts/run-convergence.sh').read_text()
        self.assertIn('swift_args=(--only-use-versions-from-resolved-file '
                      '${sandbox_args[@]+"${sandbox_args[@]}"} '
                      '${debug_info_args[@]+"${debug_info_args[@]}"})\n', runner)
        self.assertIn('  build_args=(--build-tests --only-use-versions-from-resolved-file '
                      '${sandbox_args[@]+"${sandbox_args[@]}"} '
                      '${debug_info_args[@]+"${debug_info_args[@]}"})\n', runner)
        self.assertIn('  library_args=(--target FreesideCore --only-use-versions-from-resolved-file '
                      '${sandbox_args[@]+"${sandbox_args[@]}"} '
                      '${debug_info_args[@]+"${debug_info_args[@]}"})\n', runner)
        self.assertEqual(re.findall(r'^ *swift_build (.*)$', runner, re.M),
                         ['"${library_args[@]}"', '"${build_args[@]}"'])
        self.assertEqual(re.findall(r'debug_info_args=\(([^)]*)\)', runner), ['', no_debug_info])
        self.assertIn('    --no-debug-info) debug_info_args=(' + no_debug_info + ') ;;\n', runner)
        self.assertIn("          CONVERGENCE_NO_DEBUG_INFO: '1'\n", step('Run the convergence pass (scripts/check.sh)'))
        check = (root / 'scripts/check.sh').read_text()
        self.assertIn('${CONVERGENCE_SKIP_BUILD:+--skip-build} ${CONVERGENCE_NO_DEBUG_INFO:+--no-debug-info} \\\n'
                      '    ${CONVERGENCE_FIXED_SWIFT_ENV:+--fixed-swift-env}\n', check)
        self.assertEqual(re.findall(r'^ *sandbox_args=\((.*)\)$', runner, re.M),
                         ['', '--disable-sandbox'])
        self.assertIn('if [[ -n "${APP_MACVERIFY:-}" ]]; then\n'
                      '  sandbox_args=(--disable-sandbox)\nfi\n', runner)
        scripts_ci = (root / '.github/workflows/scripts-ci.yml').read_text()
        scripts_jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)', scripts_ci, re.M | re.S))
        self.assertIn("    runs-on: ${{ inputs.macos_runner || 'xcode-27' }}\n", scripts_jobs['mac-installer'])
        for workflow in sorted((root / '.github/workflows').glob('*.y*ml')):
            workflow_text = workflow.read_text()
            self.assertNotIn('APP_MACVERIFY', workflow_text, workflow.name)
            self.assertIsNone(
                re.search(
                    r'(?im)^[ \t]*runs-on:[ \t]*(?:[^\n#]*(?<![\w-])macos-26(?![\w-])|'
                    r'(?:(?:#[^\n]*)?\n(?:[ \t]+-[ \t]+[^\n]*\n)*?[ \t]+-[ \t]+["\']?macos-26(?![\w-])))',
                    workflow_text,
                ),
                workflow.name,
            )
        self.assertEqual(re.findall(r'^ *swift_args\+=\((.*)\)$', runner, re.M),
                         ['--filter FreesideConvergenceTests', '--skip-build'])
        build_line = '        ${build_env[@]+"${build_env[@]}"} swift build "$@"\n'
        self.assertEqual(re.findall(r'^[^#\n]*\bswift build\b.*$', runner, re.M),
                         ['    echo "running: swift build $*" >&2', build_line.rstrip('\n')])
        self.assertIn('  if [[ -n "$fixed_swift_env" ]]; then\n'
                      '    build_env=(bash "$repo_root/scripts/swift-fixed-env.sh")\n  fi\n', runner)
        convergence_only = runner.index('if [[ -z "$all_tests" ]]; then\n  echo "running: swift test')
        self.assertLess(runner.index(build_line), runner.index('  swift_build "${library_args[@]}"\n'))
        self.assertLess(runner.index('  swift_build "${build_args[@]}"\n'),
                        runner.index('\nswift_args+=(--skip-build)\n'))
        self.assertLess(runner.index('\nswift_args+=(--skip-build)\n'), convergence_only)
        swift_tests = re.findall(r'^.*\bswift test "\$\{.*$', runner, re.M)
        self.assertEqual(len(swift_tests), 3)
        for line in swift_tests:
            self.assertNotIn('build_env', line)
        self.assertEqual(re.findall(r'^[^#\n]*swift-fixed-env\.sh.*$', runner, re.M),
                         ['    build_env=(bash "$repo_root/scripts/swift-fixed-env.sh")'])
        harness_cache = ("          path: .convergence-harness\n"
                         "          key: convergence-harness-v2-${{ runner.os }}-${{ runner.arch }}-"
                         "${{ steps.harness-key.outputs.tree }}\n")
        harness_miss = "        if: steps.harness.outputs.cache-hit != 'true'\n"
        harness_keys = [re.search(r'^      - name: Resolve the convergence harness key\n(.*?)(?=^      (?:- |#))',
                                  job, re.M | re.S).group(0) for job in (convergence, main)]
        self.assertEqual(harness_keys[0], harness_keys[1])
        self.assertIn('        id: harness-key\n', harness_keys[0])
        self.assertIn('tree="$(git rev-parse HEAD:daemon)"\n', harness_keys[0])
        restore = re.search(r'^      - name: Restore the convergence harness\n(.*?)(?=^      (?:- |#))',
                            convergence, re.M | re.S).group(1)
        self.assertIn('        id: harness\n        uses: actions/cache/restore@v4\n', restore)
        self.assertIn(harness_cache, restore)
        self.assertNotIn('restore-keys', restore)
        self.assertNotIn('lookup-only', restore)
        reader_steps = re.findall(r'^      - (.*?)\n(.*?)(?=^      (?:- |#)|\Z)', convergence, re.M | re.S)
        reader = {title.removeprefix('name: '): body for title, body in reader_steps}
        go_needed = "        if: steps.harness.outputs.cache-hit != 'true' || inputs.daemon_darwin\n"
        for title in ('uses: actions/setup-go@v5', 'Resolve Go cache paths',
                      'Restore Go build output'):
            self.assertIn(go_needed, reader[title], title)
        self.assertIn(
            "        if: runner.environment != 'self-hosted' && "
            "(steps.harness.outputs.cache-hit != 'true' || inputs.daemon_darwin)\n",
            reader['Cache Go modules'],
        )
        for job in (macos_tests, main):
            mod_cache = re.search(r'^      - name: Cache Go modules\n(.*?)(?=^      (?:- |#)|\Z)',
                                  job, re.M | re.S).group(1)
            self.assertIn("        if: runner.environment != 'self-hosted'\n", mod_cache)
        build_prefix = ("daemon-build-v2-${{ runner.os }}-${{ runner.arch }}-"
                        "${{ steps.go.outputs.go-version }}-rest-${{ hashFiles('daemon/go.sum') }}-")
        for job, title in ((macos_tests, 'Cache Go build output'), (main, 'Cache Go build output'),
                           (convergence, 'Restore Go build output')):
            self.assertIn('    env:\n      GOCACHE: ${{ github.workspace }}/.go-build-cache\n', job)
            self.assertIn('echo "build=$(go env GOCACHE)" >>"$GITHUB_OUTPUT"\n', job)
            build_restore = re.search(r'^      - name: ' + title + r'\n(.*?)(?=^      - )',
                                      job, re.M | re.S).group(1)
            self.assertIn('        id: go-build-cache\n', build_restore)
            self.assertEqual(build_restore.split('        with:\n')[1],
                             '          path: .go-build-cache\n'
                             '          key: ' + build_prefix + '${{ github.sha }}\n'
                             '          restore-keys: |\n'
                             '            ' + build_prefix + '\n')
            self.assertIn('        uses: actions/cache/restore@v4\n', build_restore)
        self.assertIn("        if: github.event_name == 'push'\n"
                      "        uses: actions/cache/save@v4\n"
                      "        with:\n"
                      "          path: .go-build-cache\n"
                      "          key: ${{ steps.go-build-cache.outputs.cache-primary-key }}\n",
                      main_steps['Save Go build output'])
        self.assertIn('          fetch-depth: 2\n', reader['uses: actions/checkout@v4'])
        reader_titles = [title.removeprefix('name: ') for title, _ in reader_steps]
        self.assertLess(reader_titles.index('Restore the convergence harness'),
                        reader_titles.index('uses: actions/setup-go@v5'))
        self.assertIn('        if: inputs.daemon_darwin\n',
                      reader['Record daemon darwin test identity and cache conditions'])
        self.assertIn('python3 scripts/daemon-test-shards.py metadata --evidence-dir evidence\n',
                      reader['Record daemon darwin test identity and cache conditions'])
        self.assertIn('        id: daemon-build\n        if: inputs.daemon_darwin\n'
                      '        run: bash scripts/check.sh daemon build\n',
                      reader['Build daemon (scripts/check.sh)'])
        self.assertLess(reader_titles.index('Build daemon (scripts/check.sh)'),
                        reader_titles.index('Run the convergence pass (scripts/check.sh)'))
        darwin_test = reader['Test daemon darwin 1/1 (scripts/check.sh)']
        self.assertIn("        id: daemon-darwin-test\n"
                      "        if: ${{ !cancelled() && inputs.daemon_darwin && steps.daemon-build.outcome == 'success' }}\n",
                      darwin_test)
        for line in ('          DAEMON_TEST_SHARD_KIND: darwin\n',
                     '          DAEMON_TEST_SHARD_INDEX: 1\n',
                     '          DAEMON_TEST_SHARD_COUNT: 1\n',
                     '          DAEMON_TEST_INTEGRATION_SHARDS: 3\n',
                     '          DAEMON_TEST_EVIDENCE_DIR: ${{ github.workspace }}/evidence\n',
                     '        run: bash scripts/check.sh daemon test\n'):
            self.assertIn(line, darwin_test)
        self.assertLess(reader_titles.index('Run the convergence pass (scripts/check.sh)'),
                        reader_titles.index('Test daemon darwin 1/1 (scripts/check.sh)'))
        darwin_verify = reader['Verify daemon darwin shard coverage']
        self.assertEqual(darwin_verify,
                         '        if: ${{ !cancelled() && inputs.daemon_darwin }}\n'
                         '        run: python3 scripts/daemon-test-shards.py verify --shards darwin evidence/execution.json\n')
        self.assertEqual(reader_titles.index('Verify daemon darwin shard coverage'),
                         reader_titles.index('Test daemon darwin 1/1 (scripts/check.sh)') + 1)
        self.assertIn('        if: always() && inputs.daemon_darwin\n',
                      reader['Record daemon cache size after tests'])
        darwin_upload = reader['Upload daemon darwin test evidence']
        self.assertIn('        if: always() && inputs.daemon_darwin\n', darwin_upload)
        self.assertIn('          name: convergence-daemon-darwin-1-${{ github.run_id }}-${{ github.run_attempt }}\n',
                      darwin_upload)
        self.assertIn('          if-no-files-found: error\n', darwin_upload)
        self.assertIn("          CONVERGENCE_HARNESS: ${{ steps.harness.outputs.cache-hit == 'true' && "
                      "format('{0}/.convergence-harness/freeside-signet-dev', github.workspace) || '' }}\n",
                      reader['Run the convergence pass (scripts/check.sh)'])
        self.assertEqual(len(re.findall(r'^          CONVERGENCE_HARNESS:', convergence, re.M)), 1)
        ephemeral_step = reader['Run the ephemeral client suite (scripts/check.sh)']
        self.assertNotIn('        if:', ephemeral_step)
        self.assertIn("          EPHEMERAL_FREESIDED: ${{ steps.harness.outputs.cache-hit == 'true' && "
                      "format('{0}/.convergence-harness/freesided', github.workspace) || '' }}\n",
                      ephemeral_step)
        self.assertEqual(len(re.findall(r'^          EPHEMERAL_FREESIDED:', convergence, re.M)), 1)
        self.assertIn("          EPHEMERAL_SKIP_BUILD: '1'\n", ephemeral_step)
        self.assertIn('        run: bash scripts/check.sh app ephemeral\n', ephemeral_step)
        self.assertLess(reader_titles.index('Run the convergence pass (scripts/check.sh)'),
                        reader_titles.index('Run the ephemeral client suite (scripts/check.sh)'))
        self.assertLess(reader_titles.index('Run the ephemeral client suite (scripts/check.sh)'),
                        reader_titles.index('Test daemon darwin 1/1 (scripts/check.sh)'))
        # The writer looks the key up, and builds and saves only on a miss,
        # right after the daemon build: a later test failure must not skip
        # the save.
        writer_steps = re.findall(r'^      - (.*?)\n(.*?)(?=^      (?:- |#)|\Z)', main, re.M | re.S)
        writer_titles = [title.removeprefix('name: ') for title, _ in writer_steps]
        harness_writer = {title.removeprefix('name: '): body for title, body in writer_steps}
        self.assertEqual(writer_titles[writer_titles.index('build (scripts/check.sh)') + 1:][:4],
                         ['Resolve the convergence harness key', 'Look up the convergence harness',
                          'Build the convergence harness', 'Save the convergence harness'])
        self.assertLess(writer_titles.index('Save the convergence harness'),
                        writer_titles.index('Compile every test binary'))
        lookup = harness_writer['Look up the convergence harness']
        self.assertIn('        id: harness\n        uses: actions/cache/restore@v4\n', lookup)
        self.assertIn(harness_cache + '          lookup-only: true\n', lookup)
        self.assertNotIn('restore-keys', lookup)
        self.assertEqual(harness_writer['Build the convergence harness'],
                         harness_miss + '        working-directory: daemon\n        run: |\n'
                         '          mkdir -p ../.convergence-harness\n'
                         '          go build -trimpath -o ../.convergence-harness/freeside-signet-dev '
                         './cmd/freeside-signet-dev\n'
                         '          go build -trimpath -o ../.convergence-harness/freesided '
                         './cmd/freesided\n')
        daemon_ci = (root / '.github/workflows/daemon-ci.yml').read_text()
        workflows_outside_lint = (convergence, daemon_ci.replace(jobs['linux-lint'], ''))
        for job in workflows_outside_lint:
            self.assertIsNone(re.search(r'^\s*(?:GOFLAGS|CGO_ENABLED|GOEXPERIMENT|GOTOOLCHAIN|GOARCH|GOOS|GOAMD64|GOARM64)\s*:',
                                        job, re.M))
        self.assertEqual(harness_writer['Save the convergence harness'],
                         harness_miss + '        uses: actions/cache/save@v4\n        with:\n'
                         '          path: .convergence-harness\n'
                         '          key: ${{ steps.harness.outputs.cache-primary-key }}\n')
        build = r'go build (.*?) -o (\S+) (\./cmd/freeside-signet-dev)\)?$'
        script_build = re.findall(r'^ *\(cd "\$repo_root/daemon" && ' + build, runner, re.M)
        writer_build = re.findall(r'^          ' + build, harness_writer['Build the convergence harness'], re.M)
        self.assertEqual(len(script_build), 1)
        self.assertEqual(writer_build, [('-trimpath', '../.convergence-harness/freeside-signet-dev',
                                         './cmd/freeside-signet-dev')])
        self.assertEqual(script_build[0][0], writer_build[0][0])
        self.assertEqual(script_build[0][2], writer_build[0][2])
        self.assertIn('-trimpath', script_build[0][0].split())
        self.assertEqual(runner.count('go build'), 1)
        ephemeral_runner = (root / 'scripts/run-ephemeral-client.sh').read_text()
        ephemeral_build = r'go build (.*?) -o (\S+) (\./cmd/freesided)\)?$'
        ephemeral_script_build = re.findall(r'^ *\(cd "\$repo_root/daemon" && ' + ephemeral_build,
                                            ephemeral_runner, re.M)
        ephemeral_writer_build = re.findall(r'^          ' + ephemeral_build,
                                            harness_writer['Build the convergence harness'], re.M)
        self.assertEqual(len(ephemeral_script_build), 1)
        self.assertEqual(ephemeral_writer_build, [('-trimpath', '../.convergence-harness/freesided',
                                                   './cmd/freesided')])
        self.assertEqual(ephemeral_script_build[0][0], ephemeral_writer_build[0][0])
        self.assertEqual(ephemeral_script_build[0][2], ephemeral_writer_build[0][2])
        self.assertIn('-trimpath', ephemeral_script_build[0][0].split())
        self.assertEqual(ephemeral_runner.count('go build'), 1)
        mirror = ("          path: .swiftpm-mirror\n"
                  "          key: swiftpm-mirror-v1-${{ hashFiles('app/Package.resolved') }}\n"
                  "          restore-keys: swiftpm-mirror-v1-\n")
        generate = app_jobs['generate']
        for job in (convergence, hosted, generate, app_jobs['apps'], app_jobs['apps-mac']):
            restore = re.search(r'^      - name: Restore the SwiftPM mirror\n(.*?)(?=^      - )', job, re.M | re.S).group(1)
            self.assertIn('        uses: actions/cache/restore@v4\n', restore)
            self.assertIn(mirror, restore)
        self.assertIn('ln -s "$PWD/.swiftpm-mirror" ~/Library/Caches/org.swift.swiftpm/repositories\n', convergence)
        mirror_guard = f"        if: {convergence_mirror_if}\n"
        self.assertLess(reader_titles.index('Restore the Swift build'),
                        reader_titles.index('Restore the SwiftPM mirror'))
        self.assertLess(reader_titles.index('Restore the SwiftPM mirror'),
                        reader_titles.index("Link the SwiftPM mirror into SwiftPM's cache"))
        self.assertLess(reader_titles.index("Link the SwiftPM mirror into SwiftPM's cache"),
                        reader_titles.index('Run the convergence pass (scripts/check.sh)'))
        for title in ('Restore the SwiftPM mirror', "Link the SwiftPM mirror into SwiftPM's cache"):
            self.assertIn(mirror_guard, reader[title], title)
        self.assertIn('ln -s "$PWD/.swiftpm-mirror" ~/.cache/org.swift.swiftpm/repositories\n', generate)
        for job in (app_jobs['apps'], app_jobs['apps-mac']):
            self.assertIn('ln -s "$PWD/.swiftpm-mirror" ~/Library/Caches/org.swift.swiftpm/repositories\n', job)
            self.assertNotIn('actions/cache@v4', job)
            self.assertNotIn('actions/cache/save', job)
        # The save reads the restore step's primary key by id; a renamed id
        # leaves the key empty, and cache/save then only warns.
        self.assertIn('        id: swiftpm-mirror\n        uses: actions/cache/restore@v4\n', generate)
        self.assertIn("        if: github.event_name == 'push' && steps.swiftpm-mirror.outputs.cache-hit != 'true'\n"
                      "        uses: actions/cache/save@v4\n        with:\n          path: .swiftpm-mirror\n"
                      "          key: ${{ steps.swiftpm-mirror.outputs.cache-primary-key }}\n", generate)
        generate_steps = re.findall(r'^      - (.*?)\n(.*?)(?=^      (?:- |#)|^  #|\Z)', generate, re.M | re.S)
        generate_titles = [title.removeprefix('name: ') for title, _ in generate_steps]
        generate_body = {title.removeprefix('name: '): body for title, body in generate_steps}
        gen_key_step = generate_body['Resolve the generator cache key']
        self.assertIn('        id: generator-key\n', gen_key_step)
        self.assertIn('raw="$(swift --version 2>&1)"\n', gen_key_step)
        self.assertIn('if [ -z "${ImageOS:-}" ] || [ -z "${raw}" ]; then\n', gen_key_step)
        self.assertIn('echo "image=${ImageOS}" >>"$GITHUB_OUTPUT"\n', gen_key_step)
        self.assertIn('echo "toolchain=${tag:-swift}-${hash}" >>"$GITHUB_OUTPUT"\n', gen_key_step)
        gen_cache = (
            "          path: |\n"
            "            app/.build\n"
            "            ~/.cache/org.swift.swiftpm/manifests\n"
            "          key: app-generate-v1-${{ runner.os }}-${{ runner.arch }}-"
            "${{ steps.generator-key.outputs.image }}-${{ steps.generator-key.outputs.toolchain }}-"
            "${{ hashFiles('app/Package.resolved') }}\n"
        )
        gen_restore = generate_body['Restore the generator build']
        self.assertIn('        id: generator-build\n', gen_restore)
        self.assertIn("        if: github.event_name != 'push' || steps.swiftpm-mirror.outputs.cache-hit == 'true'\n",
                      gen_restore)
        self.assertIn('        uses: actions/cache/restore@v4\n', gen_restore)
        self.assertIn(gen_cache, gen_restore)
        self.assertNotIn('restore-keys', gen_restore)
        gen_verify = generate_body['Verify generated API client (scripts/check.sh)']
        self.assertNotIn('        if:', gen_verify)
        self.assertIn('env -i ', gen_verify)
        self.assertIn('bash scripts/check.sh app generate\n', gen_verify)
        gen_save = generate_body['Save the generator build']
        self.assertIn("        if: github.event_name == 'push' && steps.generator-build.outputs.cache-hit != 'true'\n",
                      gen_save)
        self.assertIn('        uses: actions/cache/save@v4\n', gen_save)
        self.assertIn(gen_cache, gen_save)
        self.assertEqual(gen_restore.split('        with:\n', 1)[1].strip(),
                         gen_save.split('        with:\n', 1)[1].strip())
        self.assertLess(generate_titles.index('Restore the SwiftPM mirror'),
                        generate_titles.index("Link the SwiftPM mirror into SwiftPM's cache"))
        self.assertLess(generate_titles.index("Link the SwiftPM mirror into SwiftPM's cache"),
                        generate_titles.index('Resolve the generator cache key'))
        self.assertLess(generate_titles.index('Resolve the generator cache key'),
                        generate_titles.index('Restore the generator build'))
        self.assertLess(generate_titles.index('Restore the generator build'),
                        generate_titles.index('Verify generated API client (scripts/check.sh)'))
        self.assertLess(generate_titles.index('Verify generated API client (scripts/check.sh)'),
                        generate_titles.index('Save the SwiftPM mirror'))
        self.assertLess(generate_titles.index('Verify generated API client (scripts/check.sh)'),
                        generate_titles.index('Save the generator build'))
        self.assertIn('comment-tools', app_jobs)
        self.assertNotIn('app comment-tools', app_jobs['linux'])
        linux_specs = (
            ('linux', 'app', 'app/Package.resolved', 'swift-linux-build-v1',
             'Build and test the Linux targets (scripts/check.sh)', 'bash scripts/check.sh app linux'),
            ('comment-tools', 'app/CommentTools', 'app/CommentTools/Package.resolved',
             'swift-comment-tools-build-v1',
             'Test the Swift comment tools (scripts/check.sh)', 'bash scripts/check.sh app comment-tools'),
        )
        for job_name, tree_path, resolved_path, prefix, check_title, check_cmd in linux_specs:
            job = app_jobs[job_name]
            self.assertIn('    runs-on: ubuntu-latest\n', job, job_name)
            self.assertIn('    container: swift:6.3\n', job, job_name)
            self.assertNotIn('actions/cache@v4', job, job_name)
            job_steps = re.findall(r'^      - (.*?)\n(.*?)(?=^      (?:- |#)|\Z)', job, re.M | re.S)
            step_map = {title.removeprefix('name: '): body for title, body in job_steps}
            step_titles = [title.removeprefix('name: ') for title, _ in job_steps]
            self.assertIn('        id: swift-key\n', step_map['Resolve the Linux Swift build key'], job_name)
            self.assertIn('safe.directory "$GITHUB_WORKSPACE"', step_map['Resolve the Linux Swift build key'], job_name)
            self.assertIn(f'tree="$(git rev-parse HEAD:{tree_path})"',
                          step_map['Resolve the Linux Swift build key'], job_name)
            swiftpm_restore = step_map['Restore SwiftPM dependencies']
            self.assertIn('        id: swiftpm\n        uses: actions/cache/restore@v4\n', swiftpm_restore, job_name)
            self.assertIn(f"          key: swiftpm-${{{{ runner.os }}}}-${{{{ github.job }}}}-${{{{ hashFiles('{resolved_path}') }}}}\n",
                          swiftpm_restore, job_name)
            self.assertIn('          restore-keys: swiftpm-${{ runner.os }}-${{ github.job }}-\n',
                          swiftpm_restore, job_name)
            build_key = (f'{prefix}-${{{{ runner.os }}}}-${{{{ runner.arch }}}}-'
                         '${{ steps.swift-key.outputs.platform }}-${{ steps.swift-key.outputs.toolchain }}-'
                         '${{ steps.swift-key.outputs.tree }}')
            build_prefix = (f'{prefix}-${{{{ runner.os }}}}-${{{{ runner.arch }}}}-'
                            '${{ steps.swift-key.outputs.platform }}-${{ steps.swift-key.outputs.toolchain }}-')
            pr_restore = step_map['Restore the Linux Swift build']
            self.assertIn('        id: swift-build-pr\n'
                          "        if: github.event_name != 'push'\n"
                          '        uses: actions/cache/restore@v4\n', pr_restore, job_name)
            self.assertIn(f'          path: {tree_path}/.build\n'
                          f'          key: {build_key}\n'
                          f'          restore-keys: {build_prefix}\n', pr_restore, job_name)
            prepare = step_map['Prepare the restored Linux Swift build']
            self.assertIn("        if: github.event_name != 'push' && steps.swift-build-pr.outputs.cache-matched-key != ''\n",
                          prepare, job_name)
            self.assertIn(f'bash scripts/swift-build-warm.sh restore {tree_path} || status=$?', prepare, job_name)
            self.assertIn(f'if [ "$status" -eq 3 ]; then rm -rf {tree_path}/.build; elif [ "$status" -ne 0 ]; then exit "$status"; fi',
                          prepare, job_name)
            main_lookup = step_map['Look up the Linux Swift build']
            self.assertIn('        id: swift-build-main\n'
                          "        if: github.event_name == 'push'\n"
                          '        uses: actions/cache/restore@v4\n', main_lookup, job_name)
            self.assertIn(f'          path: {tree_path}/.build\n'
                          f'          key: {build_key}\n'
                          '          lookup-only: true\n', main_lookup, job_name)
            self.assertNotIn('restore-keys', main_lookup, job_name)
            self.assertIn(f'        run: {check_cmd}\n', step_map[check_title], job_name)
            record_times = step_map['Record the Linux source file times']
            self.assertIn("        if: github.event_name == 'push' && steps.swift-build-main.outputs.cache-hit != 'true'\n",
                          record_times, job_name)
            self.assertIn(f'bash scripts/swift-build-warm.sh save {tree_path}', record_times, job_name)
            save_steps = [(title.removeprefix('name: '), body) for title, body in job_steps
                          if 'actions/cache/save' in body]
            self.assertEqual([title for title, _ in save_steps],
                             ['Save SwiftPM dependencies', 'Save the Linux Swift build'], job_name)
            self.assertIn("        if: github.event_name == 'push' && steps.swiftpm.outputs.cache-hit != 'true'\n"
                          '        uses: actions/cache/save@v4\n'
                          '        with:\n'
                          '          path: ~/.cache/org.swift.swiftpm\n'
                          '          key: ${{ steps.swiftpm.outputs.cache-primary-key }}\n',
                          save_steps[0][1], job_name)
            self.assertIn("        if: github.event_name == 'push' && steps.swift-build-main.outputs.cache-hit != 'true'\n"
                          '        uses: actions/cache/save@v4\n'
                          '        with:\n'
                          f'          path: {tree_path}/.build\n'
                          '          key: ${{ steps.swift-build-main.outputs.cache-primary-key }}\n',
                          save_steps[1][1], job_name)
            self.assertLess(step_titles.index('Prepare the restored Linux Swift build'),
                            step_titles.index(check_title), job_name)
            self.assertLess(step_titles.index(check_title),
                            step_titles.index('Save SwiftPM dependencies'), job_name)
            self.assertLess(step_titles.index(check_title),
                            step_titles.index('Record the Linux source file times'), job_name)
            self.assertLess(step_titles.index('Record the Linux source file times'),
                            step_titles.index('Save the Linux Swift build'), job_name)
            result_step = step_map['Record the Linux Swift build cache result']
            self.assertIn('        if: always()\n', result_step, job_name)
            self.assertIn('pr-cache-hit=${{ steps.swift-build-pr.outputs.cache-hit }}', result_step, job_name)
            self.assertIn('pr-cache-matched-key=${{ steps.swift-build-pr.outputs.cache-matched-key }}',
                          result_step, job_name)
            self.assertIn('main-cache-hit=${{ steps.swift-build-main.outputs.cache-hit }}', result_step, job_name)
            self.assertIn(f'du -sh {tree_path}/.build', result_step, job_name)
        scripts_ci = (root / '.github/workflows/scripts-ci.yml').read_text()
        self.assertIn('  workflow_call:\n', scripts_ci)
        scripts_jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)',
                                       scripts_ci.split('\njobs:\n', 1)[1], re.M | re.S))
        self.assertEqual({name for name, body in scripts_jobs.items()
                          if re.search(r'runs-on: (?:macos|xcode|fleet-mini|\$\{\{ inputs\.macos_runner)', body)},
                         {'mac-installer'})
        self.assertIn("    if: github.event_name != 'push' && inputs.mac_installer\n", scripts_jobs['mac-installer'])
        self.assertNotIn('actions/cache/save', scripts_jobs['mac-installer'])

    def test_gocache_backdate_and_trim_removes_unused_entries_and_keeps_warm_hits(self):
        go = shutil.which('go')
        if go is None:
            self.skipTest('go not on PATH')
        workflow = (root / '.github/workflows/daemon-ci.yml').read_text()
        jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)', workflow, re.M | re.S))
        build_steps = {
            title.removeprefix('name: '): body
            for title, body in re.findall(r'^      - (.*?)\n(.*?)(?=^      - |\Z)', jobs['linux-build'], re.M | re.S)
        }
        def step_run(step_name):
            self.assertIn(step_name, build_steps, f'missing step {step_name!r}')
            match = re.search(r'^        run: \|\n(.*)', build_steps[step_name], re.M | re.S)
            self.assertIsNotNone(match, step_name)
            return textwrap.dedent(match.group(1))
        def depth2_entries(cache_dir):
            found = set()
            for bucket in cache_dir.iterdir():
                if bucket.is_dir():
                    for item in bucket.iterdir():
                        found.add(f'{bucket.name}/{item.name}')
            return found

        trim_script = step_run("Trim the build cache to this job's outputs")

        with tempfile.TemporaryDirectory() as temporary:
            base = Path(temporary)
            mod_dir = base / 'mod'
            (mod_dir / 'pkgA').mkdir(parents=True)
            (mod_dir / 'pkgB').mkdir(parents=True)
            (mod_dir / 'go.mod').write_text('module example.com/cachetest\n\ngo 1.21\n')
            (mod_dir / 'pkgA' / 'a.go').write_text('package pkgA\n\nfunc A() string { return "alpha" }\n')
            (mod_dir / 'pkgB' / 'b.go').write_text('package pkgB\n\nfunc B() string { return "beta" }\n')

            seed_cache = base / 'cache-seed'
            seed_cache.mkdir()
            go_env_base = dict(os.environ, GOTOOLCHAIN='local', GOWORK='off')

            res = subprocess.run([go, 'build', './pkgA'], cwd=mod_dir,
                                 env=dict(go_env_base, GOCACHE=str(seed_cache)),
                                 capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, res.stderr)
            entries_a = depth2_entries(seed_cache)
            self.assertTrue(any(p.endswith('-a') for p in entries_a), entries_a)
            self.assertTrue(any(p.endswith('-d') for p in entries_a), entries_a)

            res = subprocess.run([go, 'build', './pkgB'], cwd=mod_dir,
                                 env=dict(go_env_base, GOCACHE=str(seed_cache)),
                                 capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, res.stderr)
            entries_b_only = depth2_entries(seed_cache) - entries_a
            self.assertTrue(any(p.endswith('-a') for p in entries_b_only), entries_b_only)
            self.assertTrue(any(p.endswith('-d') for p in entries_b_only), entries_b_only)

            cache_no_backdate = base / 'cache-no-backdate'
            shutil.copytree(seed_cache, cache_no_backdate)
            job_start_no_bd = int(time.time())
            res = subprocess.run([go, 'build', './pkgA'], cwd=mod_dir,
                                 env=dict(go_env_base, GOCACHE=str(cache_no_backdate)),
                                 capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, res.stderr)
            ev_no_bd = base / 'work-no-bd'
            (ev_no_bd / 'evidence').mkdir(parents=True)
            res = subprocess.run(['bash', '-euo', 'pipefail', '-c', trim_script], cwd=ev_no_bd,
                                 env=dict(os.environ, GOCACHE_DIR=str(cache_no_backdate),
                                          JOB_START=str(job_start_no_bd)),
                                 capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertTrue(entries_b_only.issubset(depth2_entries(cache_no_backdate)),
                            'expected stale <61m entries to survive trim without back-dating')

            backdate_script = step_run('Back-date restored build cache mtimes')
            cache_with_backdate = base / 'cache-with-backdate'
            shutil.copytree(seed_cache, cache_with_backdate)
            job_start_bd = int(time.time())
            res = subprocess.run(['bash', '-euo', 'pipefail', '-c', backdate_script], cwd=base,
                                 env=dict(os.environ, GOCACHE_DIR=str(cache_with_backdate),
                                          JOB_START=str(job_start_bd)),
                                 capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, res.stderr)
            expected_mtime = job_start_bd - 7200
            for rel in entries_a | entries_b_only:
                self.assertEqual(int((cache_with_backdate / rel).stat().st_mtime), expected_mtime, rel)

            res = subprocess.run([go, 'build', './pkgA'], cwd=mod_dir,
                                 env=dict(go_env_base, GOCACHE=str(cache_with_backdate)),
                                 capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, res.stderr)
            refreshed_a = {rel for rel in entries_a if (cache_with_backdate / rel).stat().st_mtime >= job_start_bd}
            self.assertTrue(any(p.endswith('-a') for p in refreshed_a), refreshed_a)
            self.assertTrue(any(p.endswith('-d') for p in refreshed_a), refreshed_a)

            ev_bd = base / 'work-bd'
            (ev_bd / 'evidence').mkdir(parents=True)
            res = subprocess.run(['bash', '-euo', 'pipefail', '-c', trim_script], cwd=ev_bd,
                                 env=dict(os.environ, GOCACHE_DIR=str(cache_with_backdate),
                                          JOB_START=str(job_start_bd)),
                                 capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, res.stderr)
            trimmed_txt = (ev_bd / 'evidence' / 'cache-trimmed.txt').read_text().strip()
            self.assertTrue(trimmed_txt)
            remaining = depth2_entries(cache_with_backdate)
            self.assertEqual(entries_b_only & remaining, set())
            self.assertTrue(refreshed_a.issubset(remaining))

            res = subprocess.run([go, 'build', '-x', './pkgA'], cwd=mod_dir,
                                 env=dict(go_env_base, GOCACHE=str(cache_with_backdate)),
                                 capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertNotIn('/compile', res.stderr)

    def test_required_gate_rejects_selected_skips_and_missing_children(self):
        caller = (root / '.github/workflows/pull-request.yml').read_text()
        command = caller[caller.index('          jq -e \'keys == '):].split('<<<"$NEEDS"')[0]
        command = '\n'.join(line[10:] for line in command.splitlines()) + '<<<"$NEEDS" >/dev/null'
        components = ['daemon', 'app', 'api', 'docs', 'scripts', 'convergence', 'vocabulary']
        needs = {c: {'result': 'skipped'} for c in components}
        needs['select'] = {'result': 'success', 'outputs': {c: 'false' for c in components}}
        needs['select']['outputs']['daemon'] = 'true'
        needs['daemon']['result'] = 'success'
        needs['commit-messages'] = {'result': 'success'}
        needs['migration-history'] = {'result': 'success'}
        needs['blame-ignore-revs'] = {'result': 'success'}
        needs['tier-a-paths'] = {'result': 'success'}
        needs['credential-literals'] = {'result': 'success'}
        needs['recipe-selectors'] = {'result': 'success'}
        needs['test-guards'] = {'result': 'success'}
        def result(value):
            return subprocess.run(['bash', '-c', command], env=dict(os.environ, NEEDS=json.dumps(value)),
                                  capture_output=True).returncode
        self.assertEqual(result(needs), 0)
        for bad in ('skipped', 'failure'):
            self.assertNotEqual(result(dict(needs, daemon={'result': bad})), 0)
            self.assertNotEqual(result(dict(needs, **{'migration-history': {'result': bad}})), 0)
            self.assertNotEqual(result(dict(needs, **{'blame-ignore-revs': {'result': bad}})), 0)
            self.assertNotEqual(result(dict(needs, **{'tier-a-paths': {'result': bad}})), 0)
            self.assertNotEqual(result(dict(needs, **{'credential-literals': {'result': bad}})), 0)
            self.assertNotEqual(result(dict(needs, **{'recipe-selectors': {'result': bad}})), 0)
            self.assertNotEqual(result(dict(needs, **{'test-guards': {'result': bad}})), 0)
        self.assertNotEqual(result({k: v for k, v in needs.items() if k != 'daemon'}), 0)
        self.assertNotEqual(result(dict(needs, unexpected={'result': 'success'})), 0)

    def test_helper_and_weight_only_changes_select_daemon(self):
        caller = (root / '.github/workflows/pull-request.yml').read_text()
        body = caller.split('        run: |\n', 1)[1].split('\n  daemon:', 1)[0]
        script = '\n'.join(line[10:] for line in body.splitlines())
        # macOS ships Bash 3.2. Supply only the selector's mapfile call in
        # this fixture; hosted execution uses the native Ubuntu builtin.
        script = '''if (( BASH_VERSINFO[0] < 4 )); then
mapfile() {
  [[ $1 == -t && $2 == files ]] || return 1
  files=()
  while IFS= read -r line; do files[${#files[@]}]=$line; done
}
fi
''' + script
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            fake = directory / 'gh'
            fake.write_text('#!/bin/sh\nprintf "%s\\n" "$CHANGED_PATH"\n')
            fake.chmod(0o755)
            for path, expected in [('scripts/daemon-test-shards.py', 'true'),
                                   ('scripts/daemon-test-shards.json', 'true'),
                                   ('scripts/ci-run-durations.sh', 'false')]:
                output = directory / 'outputs'
                output.write_text('')
                env = dict(os.environ, PATH=str(directory) + os.pathsep + os.environ['PATH'],
                           CHANGED_PATH=path, CHANGED_FILES='1', GITHUB_OUTPUT=str(output),
                           GITHUB_REPOSITORY='freeside-ai/freeside', PR='1')
                result = subprocess.run(['bash', '-c', script], env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn('daemon=' + expected + '\n', output.read_text())

    def test_select_routes_in_repo_approved_and_rework_prs_to_fleet_mini(self):
        caller = (root / '.github/workflows/pull-request.yml').read_text()
        caller_jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)', caller, re.M | re.S))
        self.assertIn('      macos_runner: ${{ steps.select.outputs.macos_runner }}\n', caller_jobs['select'])
        for component in ('daemon', 'app', 'scripts', 'convergence'):
            self.assertIn('      macos_runner: ${{ needs.select.outputs.macos_runner }}\n',
                          caller_jobs[component], component)
            wf = (root / '.github/workflows' / f'{component}-ci.yml').read_text()
            self.assertRegex(
                wf,
                r'(?m)^      macos_runner:\n'
                r'        description: .*\n'
                r'        type: string\n'
                r'        default: xcode-27\n',
            )
        body = caller.split('        run: |\n', 1)[1].split('\n  daemon:', 1)[0]
        script = '\n'.join(line[10:] for line in body.splitlines())
        script = '''if (( BASH_VERSINFO[0] < 4 )); then
mapfile() {
  [[ $1 == -t && $2 == files ]] || return 1
  files=()
  while IFS= read -r line; do files[${#files[@]}]=$line; done
}
fi
''' + script
        cases = [
            ('freeside-ai/freeside', '["approved"]', 'fleet-mini'),
            ('freeside-ai/freeside', '["needs-rework"]', 'fleet-mini'),
            ('freeside-ai/freeside', '["bug","approved"]', 'fleet-mini'),
            ('freeside-ai/freeside', '[]', 'xcode-27'),
            ('freeside-ai/freeside', '["bug"]', 'xcode-27'),
            ('attacker/freeside', '["approved"]', 'xcode-27'),
            ('attacker/freeside', '["needs-rework"]', 'xcode-27'),
            ('', '["approved"]', 'xcode-27'),
            ('freeside-ai/freeside', 'not-json', 'xcode-27'),
        ]
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            fake = directory / 'gh'
            fake.write_text('#!/bin/sh\nprintf "daemon/main.go\\n"\n')
            fake.chmod(0o755)
            for head_repo, labels, expected in cases:
                output = directory / 'outputs'
                output.write_text('')
                env = dict(os.environ, PATH=str(directory) + os.pathsep + os.environ['PATH'],
                           CHANGED_FILES='1', GITHUB_OUTPUT=str(output),
                           GITHUB_REPOSITORY='freeside-ai/freeside', PR='1',
                           PR_HEAD_REPO=head_repo, PR_LABELS=labels)
                result = subprocess.run(['bash', '-c', script], env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn(f'macos_runner={expected}\n', output.read_text(), (head_repo, labels))

    def test_macos_main_wait_yields_and_fails_open(self):
        workflow = (root / '.github/workflows/daemon-ci.yml').read_text()
        jobs = dict(re.findall(r'^  ([a-z-]+):\n(.*?)(?=^  [a-z-]+:|\Z)',
                               workflow.split('\njobs:\n', 1)[1], re.M | re.S))
        body = jobs['macos-main-wait'].split('        run: |\n', 1)[1]
        script = '\n'.join(line[10:] if line.startswith('          ') else line for line in body.splitlines()) + '\n'
        syntax = subprocess.run(['bash', '-n'], input=script, capture_output=True, text=True)
        self.assertEqual(syntax.returncode, 0, syntax.stderr)
        base_time = datetime(2026, 12, 10, 2, 0, 0, tzinfo=timezone.utc)
        base_epoch = int(base_time.timestamp())
        now_iso = base_time.strftime('%Y-%m-%dT%H:%M:%SZ')
        stale_iso = (base_time - timedelta(seconds=7200)).strftime('%Y-%m-%dT%H:%M:%SZ')
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            fake_date = directory / 'date'
            fake_date.write_text('''#!/usr/bin/env python3
import os, sys
from pathlib import Path
if sys.argv[1:] != ['+%s']:
    sys.stderr.write(f'unexpected date args: {sys.argv[1:]}\\n')
    sys.exit(2)
print(Path(os.environ['WAIT_CLOCK']).read_text().strip())
''')
            fake_date.chmod(0o755)
            fake_sleep = directory / 'sleep'
            fake_sleep.write_text('''#!/usr/bin/env python3
import os, sys
from pathlib import Path
if len(sys.argv) != 2:
    sys.stderr.write(f'unexpected sleep args: {sys.argv[1:]}\\n')
    sys.exit(2)
seconds = int(sys.argv[1])
clock = Path(os.environ['WAIT_CLOCK'])
clock.write_text(str(int(clock.read_text().strip()) + seconds))
with Path(os.environ['WAIT_LOG']).open('a') as handle:
    handle.write(f'sleep:{seconds}\\n')
''')
            fake_sleep.chmod(0o755)
            fake_gh = directory / 'gh'
            fake_gh.write_text('''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
from urllib.parse import parse_qs, urlparse
if len(sys.argv) != 3 or sys.argv[1] != 'api':
    sys.exit(2)
url = sys.argv[2]
parsed = urlparse(url)
if parsed.path != 'repos/freeside-ai/freeside/actions/workflows/pull-request.yml/runs':
    sys.stderr.write(f'unexpected api path: {url}\\n')
    sys.exit(2)
params = parse_qs(parsed.query)
status = params.get('status', [''])[0]
if status not in ('queued', 'in_progress') or params.get('per_page') != ['100']:
    sys.stderr.write(f'unexpected api query: {url}\\n')
    sys.exit(2)
with Path(os.environ['WAIT_LOG']).open('a') as handle:
    handle.write(status + '\\n')
state_path = Path(os.environ['WAIT_STATE'])
state = json.loads(state_path.read_text())
responses = state['responses'][status]
index = state['index'][status]
entry = responses[index] if index < len(responses) else responses[-1]
state['index'][status] = index + 1
state_path.write_text(json.dumps(state))
if entry.get('stdout'):
    sys.stdout.write(entry['stdout'])
if entry.get('stderr'):
    sys.stderr.write(entry['stderr'])
sys.exit(entry.get('rc', 0))
''')
            fake_gh.chmod(0o755)
            def run_case(responses, **overrides):
                clock = directory / 'clock'
                state = directory / 'state.json'
                log = directory / 'calls.log'
                clock.write_text(str(base_epoch))
                log.write_text('')
                state.write_text(json.dumps({'responses': responses, 'index': {'queued': 0, 'in_progress': 0}}))
                env = dict(
                    os.environ,
                    PATH=str(directory) + os.pathsep + os.environ['PATH'],
                    GH_TOKEN='test-token',
                    REPO='freeside-ai/freeside',
                    SETTLE_SECONDS='180',
                    POLL_SECONDS='60',
                    QUIET_POLLS='2',
                    MAX_WAIT_SECONDS='1500',
                    ACTIVE_WINDOW_SECONDS='3600',
                    WAIT_CLOCK=str(clock),
                    WAIT_STATE=str(state),
                    WAIT_LOG=str(log),
                )
                env.update(overrides)
                result = subprocess.run(['bash', '-c', script], env=env, capture_output=True, text=True)
                events = log.read_text().splitlines()
                return result, events
            empty = {'rc': 0, 'stdout': json.dumps({'workflow_runs': []})}
            recent = {'rc': 0, 'stdout': json.dumps({'workflow_runs': [{'updated_at': now_iso}]})}
            stale = {'rc': 0, 'stdout': json.dumps({
                'workflow_runs': [
                    {'updated_at': stale_iso},
                    {'updated_at': None, 'created_at': stale_iso},
                ]
            })}
            result, events = run_case({'queued': [empty], 'in_progress': [empty]})
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('no active pull-request.yml runs; proceeding', result.stdout)
            self.assertEqual(result.stderr, '')
            self.assertEqual(events, ['sleep:180', 'queued', 'in_progress'])
            result, events = run_case(
                {'queued': [empty], 'in_progress': [recent, empty, recent, empty, empty]},
                SETTLE_SECONDS='0',
                POLL_SECONDS='1',
                MAX_WAIT_SECONDS='10',
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('2 consecutive quiet polls; proceeding', result.stdout)
            self.assertEqual(result.stderr, '')
            self.assertEqual(
                events,
                ['queued', 'in_progress', 'sleep:1', 'queued', 'in_progress', 'sleep:1',
                 'queued', 'in_progress', 'sleep:1', 'queued', 'in_progress', 'sleep:1',
                 'queued', 'in_progress'],
            )
            result, events = run_case({'queued': [stale], 'in_progress': [empty]}, SETTLE_SECONDS='0')
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('no active pull-request.yml runs; proceeding', result.stdout)
            self.assertEqual(result.stderr, '')
            self.assertEqual(events, ['queued', 'in_progress'])
            result, events = run_case(
                {'queued': [empty], 'in_progress': [recent]},
                SETTLE_SECONDS='0',
                POLL_SECONDS='1',
                MAX_WAIT_SECONDS='2',
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('reached 2s wait cap; proceeding', result.stdout)
            self.assertEqual(result.stderr, '')
            self.assertEqual(events, ['queued', 'in_progress', 'sleep:1', 'queued', 'in_progress', 'sleep:1'])
            result, events = run_case(
                {'queued': [empty], 'in_progress': [recent]},
                SETTLE_SECONDS='180',
                POLL_SECONDS='60',
                MAX_WAIT_SECONDS='200',
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('reached 200s wait cap; proceeding', result.stdout)
            self.assertEqual(events, ['sleep:180', 'queued', 'in_progress', 'sleep:20'])
            for label, bad_response, expected_stderr in [
                ('gh api error', {'rc': 1, 'stderr': 'HTTP 502\n'}, 'failed to query queued pull-request.yml runs; failing open'),
                ('malformed json', {'rc': 0, 'stdout': 'not-json\n'}, 'failed to parse queued pull-request.yml runs; failing open'),
                ('missing workflow_runs', {'rc': 0, 'stdout': '{}\n'}, 'failed to parse queued pull-request.yml runs; failing open'),
            ]:
                with self.subTest(case=label):
                    result, events = run_case({'queued': [bad_response], 'in_progress': [empty]})
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn(expected_stderr, result.stderr)
                    self.assertEqual(events, ['sleep:180', 'queued'])

    def test_rest_shard_passes_hinted_packages_first(self):
        listed = ['module/a', 'module/internal/ward', 'module/b', 'module/internal/store',
                  'module/internal/engine', 'module/internal/publish', 'module/cmd/freesided', 'module/c']
        hinted = ['module/cmd/freesided', 'module/internal/store', 'module/internal/publish',
                  'module/internal/engine', 'module/internal/ward']
        unhinted = ['module/a', 'module/b', 'module/c']
        self.assertEqual(shards.rest_order(listed), hinted + unhinted)
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            fixture = directory / 'fixture.json'
            data = {integration: ['TestA']} | {p: ['TestRest'] for p in listed}
            fixture.write_text(json.dumps(data))
            fake = directory / 'go'
            fake.write_text(FAKE_GO)
            fake.chmod(0o755)
            output = directory / 'rest'
            result = subprocess.run(
                [sys.executable, str(path), 'run', '--go', str(fake), '--daemon', str(directory),
                 '--kind', 'rest', '--index', '1', '--count', '1', '--evidence-dir', str(output)],
                env=dict(os.environ, SHARD_FIXTURE=str(fixture), SHARD_EXECUTE='yes'),
                capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            report = shards.read_json(output / 'execution.json')
            own = {'module/cmd/freesided', 'module/internal/store', 'module/internal/engine',
                   'module/internal/publish'}
            rest_hinted = [p for p in hinted if p not in own]
            self.assertEqual(report['commands'], [[str(fake), 'test', '-json', '-count=1'] + rest_hinted + unhinted])
            # The run-derived inventories that verify and compare read keep
            # every rest package: the hint orders only the command.
            discovered = {p: ['TestRest'] for p in listed if p not in own}
            self.assertEqual(report['inventory'], discovered)
            self.assertEqual(shards.read_json(output / 'inventory.json'), discovered)

    def test_real_child_failure_and_invalid_selection(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            fixture = directory / 'fixture.json'
            fixture.write_text(json.dumps(inventory))
            fake = directory / 'go'
            fake.write_text(FAKE_GO)
            fake.chmod(0o755)
            base = [sys.executable, str(path), 'run', '--go', str(fake), '--daemon', str(directory)]
            env = dict(os.environ, SHARD_FIXTURE=str(fixture))
            def call(*selection):
                child = dict(env, SHARD_NO_LIST='yes') if 'rest' in selection else env
                return subprocess.run(base + list(selection), env=child, capture_output=True, text=True).returncode
            # A rest inventory exists only after a successful run, so a
            # failed run also removes one an earlier run left behind.
            failed = directory / 'rest-failed'
            failed.mkdir()
            (failed / 'inventory.json').write_text('{}')
            self.assertEqual(call('--kind', 'rest', '--index', '1', '--count', '1', '--evidence-dir', str(failed)), 7)
            self.assertFalse((failed / 'inventory.json').exists())
            self.assertFalse((failed / 'execution.json').exists())
            env['SHARD_EXECUTE'] = 'signal'
            self.assertEqual(call('--kind', 'rest', '--index', '1', '--count', '1'), 143)
            del env['SHARD_EXECUTE']
            self.assertEqual(call('--kind', 'integration', '--index', '1', '--count', '2',
                                  '--integration-count', '3'), 1)
            self.assertEqual(call('--kind', 'rest', '--index', '1', '--count', '1',
                                  '--integration-count', '0'), 1)
            for selection in [('integration', '0', '2'), ('integration', '3', '2'), ('rest', '1', '2')]:
                with self.subTest(selection=selection):
                    self.assertEqual(call('--kind', selection[0], '--index', selection[1], '--count', selection[2]), 1)
            env['SHARD_EXECUTE'] = 'yes'
            # A filter in GOFLAGS would shrink a run-derived inventory.
            for goflags in ('-run=TestA', '-trimpath --skip TestA', '-test.list=.'):
                with self.subTest(goflags=goflags):
                    env['GOFLAGS'] = goflags
                    self.assertEqual(call('--kind', 'rest', '--index', '1', '--count', '1'), 1)
            env['GOFLAGS'] = '-p=2 -trimpath -runner=x'
            self.assertEqual(call('--kind', 'rest', '--index', '1', '--count', '1'), 0)
            del env['GOFLAGS']
            reports = []
            for kind, index, count in [('rest', 1, 1), ('freesided', 1, 1), ('store', 1, 1),
                                       ('engine', 1, 1), ('publish', 1, 1),
                                       ('integration', 1, 2), ('integration', 2, 2)]:
                output = directory / f'{kind}-{index}'
                env.pop('GOFLAGS', None)
                if kind == 'rest':
                    env['GOFLAGS'] = '-p=6'
                self.assertEqual(call('--kind', kind, '--index', str(index), '--count', str(count),
                                      '--integration-count', '2',
                                      '--evidence-dir', str(output)), 0)
                (output / 'metadata.json').write_text(json.dumps({
                    'tested_commit': 'head', 'production_tree': 'production',
                    'go': 'go version test', 'platform': ['darwin', 'arm64'], 'ImageOS': 'macos26',
                    'GITHUB_RUN_ID': '1', 'GITHUB_RUN_ATTEMPT': '1'}))
                reports.append(output / 'execution.json')
            self.assertEqual([shards.read_json(r)['goflags'] for r in reports], ['-p=6', '', '', '', '', '', ''])
            self.assertEqual(shards.read_json(reports[0])['commands'],
                             [[str(fake), 'test', '-json', '-count=1', 'module/rest']])
            self.assertEqual(shards.read_json(reports[0].parent / 'inventory.json'), {'module/rest': ['TestRest']})
            own_shards = [(reports[1], freesided, 'freesided', ['TestServe']),
                          (reports[2], store, 'store', ['TestStore']),
                          (reports[3], engine, 'engine', ['TestEngine']),
                          (reports[4], publish, 'publish', ['TestPublish'])]
            for report, package, _, families in own_shards:
                self.assertEqual(shards.read_json(report.parent / 'inventory.json'), {package: families})
                self.assertEqual(shards.read_json(report)['commands'],
                                 [[str(fake), 'test', '-json', '-count=1', package]])
            for _, own, name, _ in own_shards:
                fixture.write_text(json.dumps({p: n for p, n in inventory.items() if p != own}))
                for kind in ('rest', name):
                    with self.subTest(missing=name, kind=kind):
                        result = subprocess.run(base + ['--kind', kind, '--index', '1', '--count', '1',
                                                        '--evidence-dir', str(directory / f'missing-{name}-{kind}')],
                                                env=env, capture_output=True, text=True)
                        self.assertEqual(result.returncode, 1)
                        self.assertIn(f'missing or ambiguous {name} package', result.stderr)
            fixture.write_text(json.dumps(inventory))
            baseline = events(inventory) + [
                {'Package': integration, 'Test': 'FuzzThing/seed#0', 'Action': 'run'},
                {'Package': integration, 'Test': 'FuzzThing/seed#0', 'Action': 'pass'}]
            source = directory / 'baseline.jsonl'
            source.write_text('\n'.join(map(json.dumps, baseline)))
            (directory / 'metadata.json').write_text((reports[0].parent / 'metadata.json').read_text())
            (directory / 'packages.txt').write_text('\n'.join(inventory))
            listing = []
            for package, names in inventory.items():
                listing += [{'Package': package, 'Action': 'output', 'Output': n + '\n'} for n in names]
                listing.append({'Package': package, 'Action': 'pass'})
            (directory / 'discovery.jsonl').write_text('\n'.join(map(json.dumps, listing)))
            command = [sys.executable, str(path), 'compare', '--baseline', str(source)]
            self.assertEqual(subprocess.run(command + list(map(str, reports)), capture_output=True).returncode, 0)
            self.assertNotEqual(subprocess.run(command + list(map(str, reports[:-1])), capture_output=True).returncode, 0)
            baseline_identity = directory / 'metadata.json'
            saved_identity = baseline_identity.read_text()
            for field, value in [('production_tree', 'other'), ('go', 'go version other'),
                                 ('platform', ['linux', 'x86_64']), ('ImageOS', 'macos15')]:
                with self.subTest(baseline=field):
                    baseline_identity.write_text(json.dumps(dict(json.loads(saved_identity), **{field: value})))
                    result = subprocess.run(command + list(map(str, reports)), capture_output=True, text=True)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn('runner family differs', result.stderr)
            baseline_identity.write_text(saved_identity)
            # Reports must agree with raw output; stale success cannot hide a
            # truncated stream, a malformed event, or an unexecuted family.
            raw = reports[-1].parent / 'tests.jsonl'
            original = raw.read_text()
            for broken in (original.rsplit('\n', 2)[0], original + 'not JSON\n',
                           original + '[]\n', original + original):
                raw.write_text(broken)
                self.assertNotEqual(subprocess.run(command + list(map(str, reports)), capture_output=True).returncode, 0)
            raw.write_text(original)
            identity = reports[-1].parent / 'metadata.json'
            saved = identity.read_text()
            identity.write_text(saved.replace('production', 'different'))
            self.assertNotEqual(subprocess.run(command + list(map(str, reports)), capture_output=True).returncode, 0)
            identity.write_text(saved)
            with patch.dict(os.environ, GITHUB_SHA='head', GITHUB_RUN_ID='1', GITHUB_RUN_ATTEMPT='1'):
                shards.verify_reports(reports)
                shards.verify_reports(reports[:5], 'rest')
                shards.verify_reports(reports[5:], 'integration')
                for missing_index in range(1, 5):
                    with self.subTest(missing_index=missing_index), \
                            self.assertRaisesRegex(ValueError, 'missing, duplicate, or unexpected shard'):
                        shards.verify_reports(reports[:missing_index] + reports[missing_index + 1:])
                with self.assertRaisesRegex(ValueError, 'duplicate shard evidence in one attempt'):
                    shards.verify_reports(reports + reports[1:2])
                with self.assertRaisesRegex(ValueError, 'exactly one rest shard'):
                    shards.verify_reports(reports[1:2], 'rest')
                with self.assertRaisesRegex(ValueError, 'rejects a rest shard'):
                    shards.verify_reports(reports, 'integration')
                with self.assertRaises(ValueError):
                    shards.verify_reports(reports, 'other')
                rest_inventory = reports[0].parent / 'inventory.json'
                saved_inventory = rest_inventory.read_text()
                rest_inventory.write_text(json.dumps({integration: inventory[integration]}))
                with self.assertRaisesRegex(ValueError, 'rest shard omitted'):
                    shards.verify_reports(reports)
                saved_report = reports[0].read_text()
                extra = {'module/rest': ['TestRest'], store: ['TestStore']}
                rest_inventory.write_text(json.dumps(extra))
                reports[0].write_text(json.dumps(dict(json.loads(saved_report), inventory=extra)))
                with self.assertRaisesRegex(ValueError, 'rest shard omitted'):
                    shards.verify_reports(reports)
                rest_inventory.write_text(json.dumps({'module/rest': []}))
                reports[0].write_text(json.dumps(dict(json.loads(saved_report), inventory={'module/rest': []})))
                with self.assertRaisesRegex(ValueError, 'rest inventory differs from raw events'):
                    shards.verify_reports(reports[:5], 'rest')
                rest_inventory.write_text(saved_inventory)
                reports[0].write_text(json.dumps(dict(json.loads(saved_report), goflags='-skip=TestRest')))
                with self.assertRaisesRegex(ValueError, 'GOFLAGS filtered'):
                    shards.verify_reports(reports[:5], 'rest')
                reports[0].write_text(saved_report)
                saved_packages = (reports[0].parent / 'packages.json').read_text()
                for report, own, name, _ in own_shards:
                    own_inventory = report.parent / 'inventory.json'
                    saved_inventory = own_inventory.read_text()
                    own_inventory.write_text(json.dumps(dict(json.loads(saved_inventory), **{'module/rest': ['TestRest']})))
                    with self.assertRaisesRegex(ValueError, f'{name} shard omitted'):
                        shards.verify_reports(reports)
                    own_inventory.write_text(saved_inventory)
                    for each in reports:
                        (each.parent / 'packages.json').write_text(json.dumps([p for p in inventory if p != own]))
                    with self.assertRaisesRegex(ValueError, f'missing or ambiguous {name} package'):
                        shards.verify_reports(reports)
                    for each in reports:
                        (each.parent / 'packages.json').write_text(saved_packages)
                verify = [sys.executable, str(path), 'verify']
                self.assertEqual(subprocess.run(verify + ['--shards', 'rest'] + list(map(str, reports[:5])),
                                                capture_output=True).returncode, 0)
                self.assertNotEqual(subprocess.run(verify + ['--shards', 'integration'],
                                                   capture_output=True).returncode, 0)
            with patch.dict(os.environ, GITHUB_SHA='different-head'):
                with self.assertRaisesRegex(ValueError, 'another commit'):
                    shards.verify_reports(reports)
            with patch.dict(os.environ, GITHUB_RUN_ID='2'):
                with self.assertRaisesRegex(ValueError, 'another run'):
                    shards.verify_reports(reports)
            # A failed-jobs rerun leaves the passed shards' evidence in an
            # earlier attempt; each shard counts only its latest attempt.
            def rerun(report, name, **identity):
                shutil.copytree(report.parent, directory / name)
                metadata = directory / name / 'metadata.json'
                metadata.write_text(json.dumps(dict(json.loads(metadata.read_text()), **identity)))
                return directory / name / 'execution.json'
            retried = rerun(reports[-1], 'retried', GITHUB_RUN_ATTEMPT='2')
            foreign = rerun(reports[-1], 'foreign', GITHUB_RUN_ID='2', GITHUB_RUN_ATTEMPT='2')
            local = rerun(reports[-1], 'local', GITHUB_RUN_ATTEMPT='')
            invalid = [rerun(reports[-1], 'invalid-' + value, GITHUB_RUN_ATTEMPT=value)
                       for value in ('0', 'missing')]
            metadata = invalid[-1].parent / 'metadata.json'
            metadata.write_text(json.dumps({k: v for k, v in json.loads(metadata.read_text()).items()
                                            if k != 'GITHUB_RUN_ATTEMPT'}))
            raw.write_text('')  # The superseded attempt's broken evidence is never read.
            with patch.dict(os.environ, GITHUB_SHA='head', GITHUB_RUN_ID='1', GITHUB_RUN_ATTEMPT='2'):
                shards.verify_reports(reports + [retried])
                shards.verify_reports([retried] + reports)
                shards.verify_reports(reports[:-1] + [local])
                for report in invalid:
                    with self.subTest(attempt=report.parent.name), \
                            self.assertRaisesRegex(ValueError, 'invalid run attempt'):
                        shards.verify_reports(reports + [report])
                with self.assertRaisesRegex(ValueError, 'identities differ'):
                    shards.verify_reports(reports + [foreign])
            with patch.dict(os.environ, GITHUB_SHA='head', GITHUB_RUN_ID='1', GITHUB_RUN_ATTEMPT='1'):
                with self.assertRaisesRegex(ValueError, 'later attempt'):
                    shards.verify_reports(reports + [retried])
            raw.write_text(original)
            # Broken latest evidence fails; it never falls back to an older attempt.
            (retried.parent / 'tests.jsonl').write_text('')
            with patch.dict(os.environ, GITHUB_SHA='head', GITHUB_RUN_ID='1', GITHUB_RUN_ATTEMPT='2'):
                with self.assertRaises(ValueError):
                    shards.verify_reports(reports + [retried])
            source.write_text(source.read_text().rsplit('\n', 2)[0])
            self.assertNotEqual(subprocess.run(command + list(map(str, reports)), capture_output=True).returncode, 0)

    def test_local_partitions_cover_compiled_discovery_once(self):
        fixture_inventory = dict(inventory, **{'module/other': ['TestOther']})
        fixture_inventory[integration] = inventory[integration] + sorted(shards.CHECKOUT_READERS)
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            fixture = directory / 'fixture.json'
            fixture.write_text(json.dumps(fixture_inventory))
            fake = directory / 'go'
            fake.write_text(FAKE_GO)
            fake.chmod(0o755)
            env = dict(os.environ, SHARD_FIXTURE=str(fixture))
            for count, cordoned in [(2, False), (4, False), (2, True), (3, True)]:
                with self.subTest(count=count, cordoned=cordoned):
                    result = subprocess.run(
                        [sys.executable, str(path), 'local', '--count', str(count),
                         *(['--cordoned'] if cordoned else []),
                         '--go', str(fake), '--daemon', str(directory)],
                        env=env, capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    lines = [line.split(' ') for line in result.stdout.splitlines()]
                    self.assertEqual([fields for fields in lines if fields[0] == 'rest'],
                                     [['rest', freesided], ['rest', store], ['rest', publish],
                                      ['rest', engine], ['rest', 'module/rest'], ['rest', 'module/other']]
                                     if cordoned else
                                     [['rest', 'module/rest'], ['rest', freesided], ['rest', store],
                                      ['rest', engine], ['rest', publish], ['rest', 'module/other']])
                    partitions = [fields for fields in lines if fields[0] == 'integration']
                    self.assertEqual(len(partitions), count)
                    self.assertEqual(lines[-count:], partitions)
                    if cordoned and count == 3:
                        self.assertEqual(partitions[-1][2], shards.run_pattern(sorted(shards.CHECKOUT_READERS)))
                    # Run each printed pattern and account for the union: every
                    # discovered family runs once, across all the partitions.
                    executed = []
                    for kind, package, pattern in partitions:
                        self.assertEqual(package, integration)
                        run = subprocess.run([str(fake), 'test', '-json', '-run', pattern, package],
                                             env=dict(env, SHARD_EXECUTE='yes'),
                                             capture_output=True, text=True, check=True)
                        executed += [json.loads(line) for line in run.stdout.splitlines()]
                    # Each partition completes the package once; account()
                    # takes one completion for the whole union.
                    package_ends = [e for e in executed if not e.get('Test')]
                    self.assertEqual(len(package_ends), count)
                    shards.account([e for e in executed if e.get('Test')] + package_ends[:1],
                                   {integration: fixture_inventory[integration]})

    def test_local_fails_closed_without_printing(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            fixture = directory / 'fixture.json'
            fake = directory / 'go'
            fake.write_text(FAKE_GO)
            fake.chmod(0o755)
            def call(count, data, **extra):
                fixture.write_text(json.dumps(data))
                return subprocess.run(
                    [sys.executable, str(path), 'local', '--count', str(count),
                     '--go', str(fake), '--daemon', str(directory)],
                    env=dict(os.environ, SHARD_FIXTURE=str(fixture), **extra),
                    capture_output=True, text=True)
            cases = [('more partitions than families', 5, inventory, {}),
                     ('a count too large to allocate', 10**12, inventory, {}),
                     ('no partitions', 0, inventory, {}),
                     ('no integration package', 2, {'module/rest': ['TestRest']}, {}),
                     ('a missing family completion', 2, inventory, {'SHARD_LIST': 'incomplete'}),
                     ('a build failure', 2, inventory, {'SHARD_LIST': 'fail'})]
            for name, count, data, extra in cases:
                with self.subTest(name):
                    result = call(count, data, **extra)
                    self.assertEqual(result.returncode, 1, result.stderr)
                    self.assertEqual(result.stdout, '')
                    self.assertIn('daemon-test-shards:', result.stderr)
            self.assertIn('a_test.go:3: undefined: thing\n', call(2, inventory, SHARD_LIST='fail').stderr)

    def test_darwin_only_files_by_name_and_build_constraint(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            (directory / 'go.mod').write_text('module module\n')
            # Each file's constraint, and whether it is darwin-only: Linux CI
            # never compiles it, and macOS CI does.
            files = {
                'probe_darwin_test.go': ('', True), 'probe_darwin_arm64_test.go': ('', True),
                'tagged_test.go': ('//go:build darwin && cgo', True), 'notlinux_test.go': ('//go:build !linux', True),
                'unix_test.go': ('//go:build unix', False), 'either_test.go': ('//go:build darwin || linux', False),
                'live_test.go': ('//go:build darwin && live', False), 'probe_linux_test.go': ('', False),
                'probe_windows_test.go': ('', False), 'darwin_test.go': ('', False), 'arch_arm64_test.go': ('', False),
            }
            package = directory / 'internal/pkg'
            package.mkdir(parents=True)
            expected = ['TestLate']
            for index, (name, (constraint, darwin_only)) in enumerate(files.items()):
                (package / name).write_text(constraint + '\npackage pkg\n\nimport "testing"\n\n'
                                            f'func TestFile{index}(t *testing.T) {{}}\n')
                expected += [f'TestFile{index}'] if darwin_only else []
            # A late //go:build is a comment, TestMain and Testable aren't
            # tests, and a darwin-only file's helpers are never selected.
            (package / 'late_darwin_test.go').write_text(
                'package pkg\n\n//go:build linux\n\nfunc TestMain(m *testing.M) {}\n'
                'func Testable(t *testing.T) {}\nfunc helper(t *testing.T) {}\nfunc TestLate(t *testing.T) {}\n')
            (directory / 'internal/plain').mkdir()
            (directory / 'internal/plain/plain_test.go').write_text('package plain\n')
            packages = ['module/internal/pkg', 'module/internal/plain', 'elsewhere/pkg']
            self.assertEqual(shards.darwin_only_families(packages, directory),
                             {'module/internal/pkg': sorted(expected)})
            (package / 'bad_test.go').write_text('//go:build darwin & cgo\npackage pkg\n')
            with self.assertRaisesRegex(ValueError, 'malformed build constraint'):
                shards.darwin_only_families(packages, directory)

    def test_darwin_selection_runs_declared_families_and_fails_closed(self):
        selection = {'module/' + e['package']: e['families'] for e in shards.DARWIN_SELECTION}
        # A package no entry names joins with its darwin-only families alone.
        selection['module/internal/onlydarwin'] = ['TestOnDarwin']
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            (directory / 'go.mod').write_text('module module\n')
            only = directory / 'internal/onlydarwin'
            only.mkdir(parents=True)
            (only / 'probe_darwin_test.go').write_text('package onlydarwin\n\nfunc TestOnDarwin(t *testing.T) {}\n')
            (only / 'shared_test.go').write_text('package onlydarwin\n\nfunc TestShared(t *testing.T) {}\n')
            fixture = directory / 'fixture.json'
            fake = directory / 'go'
            fake.write_text(FAKE_GO)
            fake.chmod(0o755)
            env = dict(os.environ, SHARD_FIXTURE=str(fixture), SHARD_EXECUTE='yes')
            def call(data, kind, output, count='1'):
                fixture.write_text(json.dumps(data))
                result = subprocess.run([sys.executable, str(path), 'run', '--go', str(fake),
                                         '--daemon', str(directory), '--kind', kind, '--index', '1',
                                         '--count', count, '--integration-count', '1',
                                         '--evidence-dir', str(output)],
                                        env=dict(env, SHARD_NO_LIST='yes') if kind == 'rest' else env,
                                        capture_output=True, text=True)
                if result.returncode == 0:
                    (output / 'metadata.json').write_text(json.dumps({
                        'tested_commit': 'head', 'production_tree': 'production',
                        'go': 'go version test', 'platform': ['darwin', 'arm64'], 'ImageOS': 'macos26',
                        'GITHUB_RUN_ID': '1', 'GITHUB_RUN_ATTEMPT': '1'}))
                return result
            data = dict(darwin_fixture(), **{'module/internal/onlydarwin': ['TestOnDarwin', 'TestShared']})
            darwin = directory / 'darwin'
            result = call(data, 'darwin', darwin)
            self.assertEqual(result.returncode, 0, result.stderr)
            report = json.loads((darwin / 'execution.json').read_text())
            # Whole packages share one command; each filtered package runs
            # alone, because one -run pattern applies to every package.
            self.assertGreater(shards.DARWIN_PARALLEL, 3)
            base = [str(fake), 'test', '-json', '-count=1', f'-parallel={shards.DARWIN_PARALLEL}']
            whole = [p for p, families in selection.items() if families is None]
            self.assertEqual(report['commands'], [base + whole] + [
                base + ['-run', '^(' + '|'.join(sorted(families)) + ')$', p]
                for p, families in selection.items() if families is not None])
            self.assertEqual(set(json.loads((darwin / 'inventory.json').read_text())), set(selection))
            expected = {p: sorted(families or data[p]) for p, families in selection.items()}
            self.assertEqual(report['inventory'], expected)
            self.assertEqual({(c['package'], c['name']) for c in report['cases']},
                             {(p, n) for p, names in expected.items() for n in names})
            # A listed package or family that discovery cannot find fails the
            # shard instead of shrinking it.
            missing_package = {p: n for p, n in data.items() if p != 'module/internal/verify'}
            result = call(missing_package, 'darwin', directory / 'no-package')
            self.assertEqual(result.returncode, 1)
            self.assertIn('missing or ambiguous darwin package: internal/verify', result.stderr)
            missing_family = dict(data, **{'module/internal/ward':
                                           [n for n in data['module/internal/ward'] if n != 'TestPublicUnicast']})
            result = call(missing_family, 'darwin', directory / 'no-family')
            self.assertEqual(result.returncode, 1)
            with patch.object(shards, 'DARWIN_SELECTION', shards.DARWIN_SELECTION + shards.DARWIN_SELECTION[:1]), \
                    self.assertRaisesRegex(ValueError, 'duplicate darwin package'):
                shards.darwin_packages(list(data), directory)
            # A filtered package that fails after the whole-package command
            # passed still fails the shard and leaves no execution report.
            env['SHARD_EXECUTE'] = 'filtered-fail'
            failed = directory / 'filtered-fail'
            self.assertEqual(call(data, 'darwin', failed).returncode, 9)
            self.assertFalse((failed / 'execution.json').exists())
            self.assertIn('module/internal/atomicfile', (failed / 'tests.jsonl').read_text())
            env['SHARD_EXECUTE'] = 'yes'
            rest = directory / 'rest'
            self.assertEqual(call(data, 'rest', rest).returncode, 0)
            stray = directory / 'integration'
            self.assertEqual(call(data, 'integration', stray).returncode, 0)
            reports = [p / 'execution.json' for p in (darwin, rest, stray)]
            with patch.dict(os.environ, GITHUB_SHA='head', GITHUB_RUN_ID='1', GITHUB_RUN_ATTEMPT='1'):
                shards.verify_reports(reports[:1], 'darwin', directory)
                with self.assertRaisesRegex(ValueError, 'darwin-only verification rejects a rest shard'):
                    shards.verify_reports(reports[:2], 'darwin', directory)
                with self.assertRaisesRegex(ValueError, 'missing, duplicate, or unexpected shard'):
                    shards.verify_reports([reports[0], reports[2]], 'darwin', directory)
                # A full-coverage gate never accepts the darwin selection.
                with self.assertRaisesRegex(ValueError, 'missing, duplicate, or unexpected shard'):
                    shards.verify_reports(reports)
                discovered = darwin / 'inventory.json'
                saved = discovered.read_text()
                discovered.write_text(json.dumps(dict(json.loads(saved), **{'module/internal/ward':
                                      missing_family['module/internal/ward']})))
                with self.assertRaisesRegex(ValueError, 'darwin families not discovered'):
                    shards.verify_reports(reports[:1], 'darwin', directory)
                discovered.write_text(saved)
                execution = reports[0]
                saved = execution.read_text()
                narrowed = json.loads(saved)
                narrowed['inventory']['module/internal/verify'] = []
                execution.write_text(json.dumps(narrowed))
                with self.assertRaisesRegex(ValueError, 'darwin shard omitted a package or family'):
                    shards.verify_reports(reports[:1], 'darwin', directory)
                execution.write_text(saved)
                verify = [sys.executable, str(path), 'verify', '--daemon', str(directory)]
                self.assertEqual(subprocess.run(verify + ['--shards', 'darwin', str(reports[0])],
                                                capture_output=True).returncode, 0)
                self.assertNotEqual(subprocess.run(verify + ['--shards', 'darwin', str(reports[1])],
                                                   capture_output=True).returncode, 0)

    def test_cohort_timing_includes_trigger_queues_children_and_attempts(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            fake = directory / 'gh'
            fake.write_text('''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
args = ' '.join(sys.argv)
name = 'jobs.json' if '/jobs?' in args else ('run.json' if '/attempts/' in args else 'original.json')
print((Path(os.environ['TIMING_FIXTURE']) / name).read_text())
''')
            fake.chmod(0o755)
            env = dict(os.environ, PATH=str(directory) + os.pathsep + os.environ['PATH'],
                       TIMING_FIXTURE=str(directory))
            def stamp(seconds):
                return '2026-10-19T00:%02d:%02dZ' % divmod(seconds, 60)
            def job(name, start, end, conclusion='success'):
                return {'run_id': 1, 'run_attempt': 1, 'name': name, 'status': 'completed',
                        'started_at': stamp(start), 'completed_at': stamp(end), 'conclusion': conclusion,
                        'steps': [{'name': 'setup', 'status': 'completed', 'conclusion': 'success',
                                   'started_at': stamp(start), 'completed_at': stamp(start + 1)}]}
            sample = {'cohort': 'baseline', 'run': 1, 'attempt': 1}
            run = {'id': 1, 'run_attempt': 1, 'head_sha': 'head', 'created_at': stamp(0),
                   'run_started_at': stamp(2), 'event': 'pull_request', 'status': 'completed',
                   'conclusion': 'success', 'pull_requests': []}
            original = {'id': 1, 'created_at': stamp(0)}
            jobs = [job('select components', 2, 5), job('daemon / linux (build, test, vet, lint)', 10, 100),
                    job('daemon / macos (build, test)', 15, 130), job('required', 135, 140)]
            def report(current=jobs):
                (directory / 'run.json').write_text(json.dumps(run))
                (directory / 'original.json').write_text(json.dumps(original))
                (directory / 'jobs.json').write_text(json.dumps([{'jobs': current}]))
                (directory / 'samples.json').write_text(json.dumps([sample]))
                result = subprocess.run(['bash', str(root / 'scripts/ci-run-durations.sh'),
                                         '--cohort', str(directory / 'samples.json'), '--out', str(directory / 'out')],
                                        env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                return json.loads((directory / 'out/report.json').read_text())
            result = report()['samples'][0]
            self.assertTrue(result['complete'])
            self.assertEqual(result['daemon_seconds'], 130)
            self.assertEqual(result['linux_seconds'], 100)
            self.assertEqual(result['required_seconds'], 140)
            self.assertEqual(result['initial_queue_seconds'], 2)
            self.assertEqual(result['internal_queue_seconds']['macos (build, test)'], 10)
            self.assertEqual(result['daemon_runner_seconds'], 205)
            self.assertEqual(result['total_runner_seconds'], 213)
            self.assertFalse(report(jobs[:-1])['samples'][0]['complete'])
            self.assertFalse(report(jobs[1:])['samples'][0]['complete'])
            run.update(status='in_progress', conclusion=None)
            pending = report(jobs + [dict(job('convergence / tests', 10, 150), status='in_progress',
                                         completed_at=None, conclusion=None)])
            self.assertFalse(pending['samples'][0]['complete'])
            self.assertIsNone(pending['samples'][0]['total_runner_seconds'])
            self.assertEqual(pending['medians'], {})
            run.update(status='completed', conclusion='success')
            for bad in ('failure', 'skipped'):
                broken = [dict(j, conclusion=bad) if 'macos' in j['name'] else j for j in jobs]
                self.assertFalse(report(broken)['samples'][0]['complete'])
            for broken in (jobs[:-2] + jobs[-1:], jobs + jobs[1:2],
                           [dict(j, completed_at=None) if 'macos' in j['name'] else j for j in jobs]):
                self.assertFalse(report(broken)['samples'][0]['complete'])
            sample['excluded_reason'] = 'Actions incident'
            self.assertFalse(report()['samples'][0]['complete'])
            del sample['excluded_reason']
            sample.update(cohort='candidate', integration_shards=3)
            children = [job('select components', 2, 5), job('daemon / linux (build, vet, lint)', 10, 62),
                        job('daemon / linux (build, test, vet, lint)', 65, 70),
                        job('daemon / macos (build, test)', 85, 90), job('required', 95, 100)]
            for platform in ('linux', 'macos'):
                children.append(job(f'daemon / {platform} (test, rest 1/1)', 10, 60))
                for index in range(1, 4):
                    children.append(job(f'daemon / {platform} (test, integration {index}/3)', 10, 60))
            result = report(children)['samples'][0]
            self.assertTrue(result['complete'])
            self.assertEqual(result['daemon_seconds'], 90)
            self.assertFalse(report(children[:-1])['samples'][0]['complete'])
            self.assertFalse(report([children[2], children[3]])['samples'][0]['complete'])
            # After #2742 lint is its own job beside build and vet; a run with
            # only half of the new pair, or with both shapes, is incomplete.
            split = [job('daemon / linux (build, vet)', 10, 40), job('daemon / linux (lint)', 10, 62)]
            self.assertTrue(report(children[:1] + split + children[2:])['samples'][0]['complete'])
            for broken in (children[:1] + split[1:] + children[2:], children[:2] + split[1:] + children[2:],
                           children[:1] + split[:1] + children[2:]):
                self.assertFalse(report(broken)['samples'][0]['complete'])
            # A fresh trigger for attempt 2, never the original created_at.
            sample.update(attempt=2, triggered_at=stamp(200), trigger_source='recorded API rerun request')
            run['run_attempt'] = 2
            run['created_at'] = stamp(201)
            for child in children:
                child['run_attempt'] = 2
                for timed in [child] + child['steps']:
                    for key in ('started_at', 'completed_at'):
                        minutes, seconds = map(int, timed[key][14:19].split(':'))
                        timed[key] = stamp(minutes * 60 + seconds + 200)
            result = report(children)['samples'][0]
            self.assertTrue(result['complete'])
            self.assertEqual(result['daemon_seconds'], 90)
            del sample['triggered_at']
            self.assertFalse(report(children)['samples'][0]['complete'])
            sample['triggered_at'] = stamp(230)
            self.assertFalse(report(children)['samples'][0]['complete'])
            original['created_at'] = stamp(100)
            sample['triggered_at'] = stamp(99)
            self.assertIn('trigger precedes run creation', report(children)['samples'][0]['error'])
            del sample['triggered_at']
            self.assertFalse(report(children)['samples'][0]['complete'])


unittest.main(argv=['shard-regressions'], verbosity=2)
PY
