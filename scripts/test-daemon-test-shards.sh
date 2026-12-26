#!/usr/bin/env bash
# Hermetic tests of compiled and run-event discovery, coverage accounting,
# and CI gates. The workflow tests parse .github/workflows/ with ruby's
# standard YAML library and run the live scripts against stand-ins, so they
# need ruby and jq on PATH.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
python3 - "$ROOT" <<'PY'
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone
import importlib.util
import itertools
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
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
daemoncompose = 'module/internal/daemoncompose'
signet = 'module/internal/signet'
cordon = 'module/internal/cordon'
inventory = {integration: ['ExampleThing', 'FuzzThing', 'TestA', 'TestNew'], 'module/rest': ['TestRest'],
             freesided: ['TestResume', 'TestServe', 'TestStop'], store: ['TestStore'], engine: ['TestEngine'],
             publish: ['TestPublish'], daemoncompose: ['TestCompose'], signet: ['TestSignet'],
             cordon: ['TestCordon']}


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
            engine: ['TestEngine'], daemoncompose: ['TestCompose'], signet: ['TestSignet']}
    for entry in shards.DARWIN_SELECTION:
        data['module/' + entry['package']] = (entry['families'] or ['TestWhole']) + ['TestUnlisted']
    return data


READ_WORKFLOWS = ('puts JSON.generate(ARGV.to_h { |p| '
                  '[File.basename(p), YAML.safe_load(File.read(p), aliases: true)] })')
WORKFLOWS = json.loads(subprocess.run(
    ['ruby', '-ryaml', '-rjson', '-e', READ_WORKFLOWS,
     *map(str, sorted((root / '.github/workflows').glob('*.y*ml')))],
    check=True, stdout=subprocess.PIPE, text=True).stdout)
SELF_HOSTED = 'fleet-mini'
REPOSITORY = 'freeside-ai/freeside'
STATES = ('success', 'failure', 'cancelled')
TOKEN = re.compile(r"\s*(?:(&&|\|\||==|!=|!|\(|\)|,)|'((?:[^']|'')*)'|([A-Za-z_][\w.*-]*)|(\d+))\s*")
MAPFILE_FOR_BASH_3 = '''if (( BASH_VERSINFO[0] < 4 )); then
mapfile() {
  [[ $1 == -t && $2 == files ]] || return 1
  files=()
  while IFS= read -r line; do files[${#files[@]}]=$line; done
}
fi
'''


def evaluate(expression, context, state='success'):
    if isinstance(expression, bool):
        return expression, False
    text = str(expression).strip()
    if text.startswith('${{') and text.endswith('}}') and text.count('${{') == 1:
        text = text[3:-2].strip()
    tokens, position = [], 0
    while position < len(text):
        match = TOKEN.match(text, position)
        if not match:
            raise ValueError(f'unsupported expression: {text!r} at {position}')
        position = match.end()
        operator, string, name, number = match.groups()
        tokens.append(('operator', operator) if operator else ('name', name) if name else
                      ('value', int(number) if number else string.replace("''", "'")))
    functions = {'always': lambda: True, 'contains': lambda text, part: part.lower() in text.lower(),
                 'format': str.format, 'toJSON': json.dumps,
                 **{function: lambda value=value: state == value for function, value in
                    zip(('success', 'failure', 'cancelled'), STATES)}}
    asks_status = any(token in [('name', f) for f in ('always', 'success', 'failure', 'cancelled')]
                      for token in tokens)

    def take(operator):
        found = tokens[:1] == [('operator', operator)]
        if found:
            tokens.pop(0)
        return found

    def primary():
        if take('!'):
            return not primary()
        if take('('):
            value = either()
        else:
            kind, value = tokens.pop(0)
            if kind == 'operator':
                raise ValueError(f'unsupported expression: {text!r}')
            if kind == 'value' or value in ('true', 'false'):
                return value == 'true' if kind == 'name' else value
            if not take('('):
                return context[value]
            arguments = []
            while tokens[:1] != [('operator', ')')]:
                arguments.append(either())
                take(',')
            value = functions[value](*arguments)
        if not take(')'):
            raise ValueError(f'unsupported expression: {text!r}')
        return value

    def comparison():
        value = primary()
        while tokens and tokens[0] in (('operator', '=='), ('operator', '!=')):
            _, operator = tokens.pop(0)
            value = (value == primary()) == (operator == '==')
        return value

    def both():
        value = comparison()
        while take('&&'):
            right = comparison()
            value = value and right
        return value

    def either():
        value = both()
        while take('||'):
            right = both()
            value = value or right
        return value

    value = either()
    if tokens:
        raise ValueError(f'unsupported expression: {text!r}')
    return value, asks_status


def runs(condition, context, state='success'):
    if condition is None:
        return state == 'success'
    value, asks_status = evaluate(condition, context, state)
    return bool(value) and (asks_status or state == 'success')


def render(template, context):
    if not isinstance(template, str):
        return template
    if re.fullmatch(r'\s*\$\{\{((?!\$\{\{).)*\}\}\s*', template, re.S):
        return evaluate(template, context)[0]
    return re.sub(r'\$\{\{.*?\}\}', lambda m: shell_text(evaluate(m.group(), context)[0]), template, flags=re.S)


def shell_text(value):
    if value is None:
        return ''
    return str(value).lower() if isinstance(value, bool) else str(value)


def triggers(workflow):
    declared = workflow.get('true', workflow.get('on'))
    if isinstance(declared, str):
        declared = [declared]
    return declared if isinstance(declared, dict) else dict.fromkeys(declared)


def event_context(event):
    return {'github.event_name': event, 'github.workspace': '/workspace', 'github.sha': 'a' * 40,
            'github.ref': 'refs/heads/main' if event == 'push' else 'refs/pull/1/merge',
            'github.repository': REPOSITORY, 'github.run_id': 1, 'github.run_attempt': 1,
            'runner.os': 'macOS', 'runner.arch': 'ARM64', 'runner.temp': '/runner-temp',
            'runner.environment': 'github-hosted'}


def called_context(file, event, given=None):
    declared = ((triggers(WORKFLOWS[file]).get('workflow_call') or {}).get('inputs') or {})
    return event_context(event) | {
        f'inputs.{name}': None if given is None else given.get(name, spec.get('default'))
        for name, spec in declared.items()}


def runner_label(job, context):
    label, = job['runs-on'] if isinstance(job['runs-on'], list) else [job['runs-on']]
    return str(render(label, context))


def names_self_hosted_runner(job):
    return SELF_HOSTED in json.dumps([job.get('runs-on'), job.get('strategy')]).lower()


def on_its_runner(job, context):
    environment = 'self-hosted' if runner_label(job, context) == SELF_HOSTED else 'github-hosted'
    return context | {'runner.environment': environment}


def matrix_rows(job):
    matrix = dict((job.get('strategy') or {}).get('matrix') or {})
    include = matrix.pop('include', [])
    if 'exclude' in matrix or (matrix and include):
        raise ValueError(f'unsupported matrix: {matrix}')
    axes = [dict(zip(matrix, values)) for values in itertools.product(*matrix.values())] if matrix else []
    return [{f'matrix.{key}': value for key, value in row.items()} for row in axes + include or [{}]]


def shell_commands(text):
    text = re.sub(r'(?m)(?:^|[ \t])#.*$|^[ \t]*echo\b[^&;|\n]*$', '', text)
    return re.sub(r'\s*\\\n\s*', ' ', text)


def steps_running(job, command):
    return [step for step in job.get('steps', []) if command in shell_commands(step.get('run', ''))]


def step_running(job, command):
    found = steps_running(job, command)
    if len(found) != 1:
        raise ValueError(f'{len(found)} steps run {command!r}, want 1')
    return found[0]


def step_with_id(job, name):
    return next(step for step in job['steps'] if step.get('id') == name)


def environments(file, job):
    return [env for env in (WORKFLOWS[file].get('env'), job.get('env'),
                            *(step.get('env') for step in job['steps'])) if env]


def clean_environment():
    return {name: value for name, value in os.environ.items() if not name.startswith('GIT_')}


def stand_in(directory, name, text):
    file = directory / name
    file.write_text(text)
    file.chmod(0o755)
    return file


def run_step(step, context, cwd, env, prefix=''):
    options = {None: ['-e'], 'bash': ['--noprofile', '--norc', '-eo', 'pipefail']}[step.get('shell')]
    with tempfile.TemporaryDirectory() as temporary:
        output = Path(temporary) / 'output'
        output.touch()
        given = {name: shell_text(render(value, context)) for name, value in (step.get('env') or {}).items()}
        result = subprocess.run(['bash', *options, '-c', prefix + render(step['run'], context)],
                                cwd=cwd / step.get('working-directory', '.'), stdin=subprocess.DEVNULL,
                                env=env | given | {'GITHUB_OUTPUT': str(output), 'GITHUB_STEP_SUMMARY': os.devnull},
                                capture_output=True, text=True)
        return result, dict(line.split('=', 1) for line in output.read_text().splitlines())


def run_job(job, context, cwd, env):
    env = env | {name: shell_text(render(value, context)) for name, value in (job.get('env') or {}).items()}
    state = 'success'
    for step in job['steps']:
        if 'run' in step and runs(step.get('if'), context, state):
            result, _ = run_step(step, context, cwd, env)
            if result.returncode and not step.get('continue-on-error'):
                state = 'failure'
    return state


def select_components(paths, labels=(), head_repo=REPOSITORY, **override):
    job = WORKFLOWS['pull-request.yml']['jobs']['select']
    name, = set(re.findall(r'steps\.([\w-]+)\.outputs', json.dumps(job['outputs'])))
    step = step_with_id(job, name)
    context = event_context('pull_request') | {
        'github.token': 'test-token', 'github.event.pull_request.number': 1,
        'github.event.pull_request.changed_files': len(paths),
        'github.event.pull_request.head.repo.full_name': head_repo,
        'github.event.pull_request.labels.*.name': list(labels)}
    with tempfile.TemporaryDirectory() as temporary:
        directory = Path(temporary)
        stand_in(directory, 'gh', '#!/bin/sh\nprintf "%s\\n" "$CHANGED_PATHS"\n')
        env = dict(clean_environment(), PATH=str(directory) + os.pathsep + os.environ['PATH'],
                   CHANGED_PATHS='\n'.join(paths), GITHUB_REPOSITORY=REPOSITORY)
        result, outputs = run_step(dict(step, env=step['env'] | override), context, directory, env,
                                   MAPFILE_FOR_BASH_3)
    if result.returncode:
        raise ValueError(result.stderr)
    context = {f'steps.{step["id"]}.outputs.{name}': value for name, value in outputs.items()}
    return {name: render(value, context) for name, value in job['outputs'].items()}


def scheduled(jobs, context):
    def ancestors(name):
        needs = jobs[name].get('needs') or []
        direct = {needs} if isinstance(needs, str) else set(needs)
        return direct.union(*map(ancestors, direct))

    def starts(name):
        state = 'success' if all(map(starts, ancestors(name))) else 'skipped'
        return runs(jobs[name].get('if'), context, state)

    return {name: job for name, job in jobs.items() if starts(name)}


def pull_request_jobs(paths, **pull_request):
    outputs = select_components(paths, **pull_request)
    context = event_context('pull_request') | {f'needs.select.outputs.{k}': v for k, v in outputs.items()}
    for name, job in scheduled(WORKFLOWS['pull-request.yml']['jobs'], context).items():
        if 'uses' not in job:
            yield 'pull-request.yml', name, job, context
            continue
        file = Path(job['uses']).name
        called = called_context(file, 'pull_request',
                                {k: render(v, context) for k, v in (job.get('with') or {}).items()})
        for child, child_job in scheduled(WORKFLOWS[file]['jobs'], called).items():
            yield file, child, child_job, called


def push_jobs(file):
    context = called_context(file, 'push')
    for name, job in scheduled(WORKFLOWS[file]['jobs'], context).items():
        yield file, name, job, context


def with_step_outcomes(job, context, output):
    outputs = set(re.findall(r'steps\.[\w-]+\.outputs\.[\w-]+', json.dumps(job)))
    context = on_its_runner(job, context) | dict.fromkeys(outputs, output)
    for step in job.get('steps', []):
        if 'id' in step:
            context[f'steps.{step["id"]}.outcome'] = 'success' if runs(step.get('if'), context) else 'skipped'
    return context


def shards_run_by(jobs):
    jobs = list(jobs)
    cached, uncached = (shards_run_with(jobs, output) for output in ('true', ''))
    if cached != uncached:
        raise ValueError(f'cache hits change the shards: {cached} != {uncached}')
    return cached


def shards_run_with(jobs, output):
    found = []
    for file, _, job, context in jobs:
        for row in matrix_rows(job):
            scope = with_step_outcomes(job, context | row, output)
            platform = 'linux' if runner_label(job, scope).startswith('ubuntu') else 'macos'
            for step in steps_running(job, 'scripts/check.sh daemon test'):
                if runs(step.get('if'), scope):
                    env = {name: value for source in (WORKFLOWS[file], job, step)
                           for name, value in (source.get('env') or {}).items()}
                    found.append((platform, *(str(render(env['DAEMON_TEST_' + name], scope)) for name in
                                              ('SHARD_KIND', 'SHARD_INDEX', 'SHARD_COUNT', 'INTEGRATION_SHARDS'))))
    return sorted(found)


def full_shard_set(platform, integration_count, **counts):
    counts = dict.fromkeys(('rest', *shards.OWN_PACKAGES), 1) | {'integration': integration_count} | counts
    return sorted((platform, kind, str(index), str(count), str(integration_count))
                  for kind, count in counts.items() for index in range(1, count + 1))


def broken_results(good):
    for child in good:
        opposite = 'success' if good[child]['result'] == 'skipped' else 'skipped'
        for result in ('failure', 'cancelled', opposite):
            yield f'{child} {result}', good | {child: dict(good[child], result=result)}
        yield f'{child} missing', {name: value for name, value in good.items() if name != child}
    yield 'unexpected child', good | {'unexpected': {'result': 'success', 'outputs': {}}}


def commit_tree(directory, files):
    env = clean_environment() | {'GIT_CONFIG_GLOBAL': os.devnull, 'GIT_CONFIG_NOSYSTEM': '1'}

    def git(*arguments):
        return subprocess.run(['git', '-c', 'user.name=t', '-c', 'user.email=t@example.com', *arguments],
                              cwd=directory, env=env, check=True, capture_output=True, text=True).stdout.strip()
    git('init', '-q')
    for change in files:
        for name, text in change.items():
            (directory / name).parent.mkdir(parents=True, exist_ok=True)
            (directory / name).write_text(text)
        git('add', '-A')
        git('commit', '-q', '-m', 'fixture')
    return lambda path: git('rev-parse', f'HEAD:{path}')


def cache_steps(job, path):
    return [step for step in job.get('steps', []) if step.get('uses', '').startswith('actions/cache')
            and os.path.normpath(step['with']['path'].strip()) == path]


def cache_writers(path, prefix):
    return [job for workflow in WORKFLOWS.values() for job in workflow['jobs'].values()
            if any(step['with']['key'].startswith(prefix) for step in cache_steps(job, path))
            and any('/restore@' not in step['uses'] for step in cache_steps(job, path))]


def convergence_bundle_flags(no_debug_info):
    script = (root / 'scripts/run-convergence.sh').read_text()
    option, = re.findall(r'--no-debug-info\) (debug_info_args=\(.*?\))', script)
    build, = re.findall(r'^ *(build_args=\(.*\))$', script, re.M)
    commands = [option] * no_debug_info + [build, 'printf "%s\\n" "${build_args[@]}"']
    printed = subprocess.run(['bash', '-c', '\n'.join(commands)],
                             capture_output=True, text=True, check=True, env=clean_environment())
    return sorted(printed.stdout.split())


def go_builds(text):
    builds = {}
    for arguments in re.findall(r'\bgo build ([^\n)]*)', shell_commands(text)):
        words = shlex.split(arguments)
        output = words.index('-o')
        builds[words[-1]] = sorted(words[:output] + words[output + 2:-1])
    return builds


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
            third = write('third.jsonl', [
                {'Time': '2026-12-09T10:00:00.5Z', 'Package': freesided, 'Action': 'start'},
                done('TestResume/20261211-abc/quota-park', 6, 8, freesided),
                done('TestResume/20261212-def/quota-park', 3, 8, freesided),
                done('TestResume', 0, 8, freesided), done('TestServe', 1, 10, freesided)])
            current = directory / 'current.json'
            current.write_text(json.dumps({'integration': {'TestRemoved': 1}, 'freesided': {}}))
            command = [sys.executable, str(path), 'weights', '--weights', str(current)]
            result = subprocess.run(command + [first, second, third], capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            expected = {'integration': {'ExampleThing': 0.01, 'TestA': 2.5, 'TestB': 0.5, 'TestC': 2.0,
                                        'TestD': 0.62, 'TestE': 0.38, 'TestZero': 0.01},
                        'freesided': {'TestResume': 9.0, 'TestServe': 1.0}}
            self.assertEqual(result.stdout, json.dumps(expected, indent=2, sort_keys=True) + '\n')
            current.write_text(result.stdout)
            for kind, weights in expected.items():
                self.assertEqual(shards.kind_weights(current, kind), weights)
            self.assertEqual(shards.kind_weights(current, 'store'), {})
            rest_only = write('rest.jsonl', [done('TestRest', 3, package='module/rest')])
            for inputs, error in (([first, first, third], 'duplicate integration family'),
                                  ([first], 'no test events for a weighted kind: freesided'),
                                  ([rest_only], 'no test events for a weighted kind: freesided, integration')):
                with self.subTest(inputs=inputs):
                    result = subprocess.run(command + inputs, capture_output=True, text=True)
                    self.assertEqual((result.returncode, result.stdout), (1, ''))
                    self.assertIn(error, result.stderr)
            current.write_text('{"TestA": 2.5}')
            with self.assertRaisesRegex(ValueError, 'must map each shard kind'):
                shards.kind_weights(current, 'integration')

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
        self.assertEqual(len(report['cases']), 15)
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

    def test_every_shard_runs_once_per_platform_and_event(self):
        pushed = shards_run_by(push_jobs('daemon-ci.yml'))
        counts = {shard[4] for shard in pushed}
        self.assertEqual(len(counts), 1, counts)
        full = {'linux': full_shard_set('linux', int(*counts), freesided=4, store=2),
                'macos': full_shard_set('macos', int(*counts))}
        self.assertEqual(pushed, sorted(full['linux'] + full['macos']))
        darwin = [('macos', 'darwin', '1', '1', *counts)]
        homes = ((['daemon/main.go'], 'convergence-ci.yml'),
                 (['daemon/main.go', 'app/Package.swift'], 'daemon-ci.yml'),
                 (['scripts/daemon-test-shards.py'], 'daemon-ci.yml'))
        for (paths, runner), labels in itertools.product(homes, ((), ('approved',))):
            with self.subTest(paths=paths, labels=labels):
                jobs = list(pull_request_jobs(paths, labels=labels))
                self.assertEqual(shards_run_by(jobs), sorted(full['linux'] + darwin))
                self.assertEqual(shards_run_by(job for job in jobs if job[0] == runner and job[1] != 'linux-tests'),
                                 darwin)
        for name, job in WORKFLOWS['daemon-ci.yml']['jobs'].items():
            if len(matrix_rows(job)) > 1 and steps_running(job, 'scripts/check.sh daemon test'):
                self.assertIs(job['strategy'].get('fail-fast'), False, name)
        main = WORKFLOWS['daemon-ci.yml']['jobs']['macos-main']
        context = with_step_outcomes(main, event_context('push'), '')
        tests = steps_running(main, 'scripts/check.sh daemon test')
        for step in tests[1:]:
            with self.subTest(after_a_failed_shard=step.get('env')):
                self.assertTrue(runs(step.get('if'), context, 'failure'))
        push = triggers(WORKFLOWS['daemon-ci.yml'])['push']
        self.assertIn('main', push['branches'])
        self.assertLessEqual({'daemon/**', 'scripts/daemon-test-shards.py', 'scripts/daemon-test-shards.json'},
                             set(push['paths']))
        self.assertFalse([path for path in push['paths'] if path.startswith('!') and not path.endswith('.md')])

    def test_required_gate_passes_only_when_every_child_did_what_select_asked(self):
        jobs = WORKFLOWS['pull-request.yml']['jobs']
        gate_id, = (name for name, job in jobs.items() if job.get('name', name) == 'required')
        gate = jobs[gate_id]
        for state in STATES:
            self.assertTrue(runs(gate.get('if'), event_context('pull_request'), state), state)
        self.assertEqual(set(gate['needs']), set(jobs) - {gate_id})
        for file, workflow in WORKFLOWS.items():
            for name, job in workflow['jobs'].items():
                with self.subTest(file=file, job=name):
                    self.assertFalse([part for part in (job, *job.get('steps', [])) if part.get('continue-on-error')])
        outputs = select_components(['README.md'])
        components = [name for name, job in jobs.items() if name != gate_id and 'if' in job]
        cases = []
        self.assertEqual(len(set(jobs['select']['outputs'].values())), len(outputs))
        for selected in (components, [], *([name] for name in components)):
            chosen = outputs | {name: str(name in selected).lower() for name in components}
            context = {f'needs.select.outputs.{name}': value for name, value in chosen.items()}
            good = {name: {'result': 'success' if runs(jobs[name].get('if'), context) else 'skipped', 'outputs': {}}
                    for name in gate['needs']}
            self.assertEqual([name for name in components if good[name]['result'] == 'success'], selected)
            good['select']['outputs'] = chosen
            cases += [(f'selected={selected}: {label}', needs, expected) for label, needs, expected in
                      [('good', good, 'success')] + [(*bad, 'failure') for bad in broken_results(good)]]
            cases.append((f'selected={selected}: no selection', good | {
                'select': {'result': 'success', 'outputs': {}}}, 'failure'))
        self.check_gate(gate, event_context('pull_request'), cases, root)

    def check_gate(self, gate, context, cases, cwd, **env):
        def outcome(needs):
            return run_job(gate, context | {'needs': needs}, cwd, clean_environment() | env)
        with ThreadPoolExecutor(4) as pool:
            outcomes = list(pool.map(outcome, [needs for _, needs, _ in cases]))
        for (label, _, expected), actual in zip(cases, outcomes):
            with self.subTest(needs=label):
                self.assertEqual(actual, expected)

    def test_platform_gates_need_every_child_and_verify_all_evidence(self):
        jobs = WORKFLOWS['daemon-ci.yml']['jobs']
        children = {'linux': {name for name in jobs if name.startswith('linux-')},
                    'macos': {'macos-tests', 'macos-main'}}
        contexts = {'push': called_context('daemon-ci.yml', 'push')} | {
            event: called_context('daemon-ci.yml', 'pull_request', {'darwin_in_convergence': elsewhere})
            for event, elsewhere in (('pull_request', False), ('pull_request, darwin in convergence', True))}
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            (directory / 'scripts').symlink_to(root / 'scripts')
            path_with_python = str(directory / 'bin') + os.pathsep + os.environ['PATH']
            (directory / 'bin').mkdir()
            stand_in(directory / 'bin', 'python3', f'''#!/bin/sh
case " $* " in
  *" verify "*) printf '%s\\n' "$*" >>"$VERIFIED"; exit "$VERIFY_STATUS" ;;
esac
exec {shlex.quote(sys.executable)} "$@"
''')
            for platform, needed in children.items():
                gate = jobs[platform]
                self.assertEqual(set(gate['needs']), needed)
                for event, context in contexts.items():
                    if platform == 'macos' and context['inputs.darwin_in_convergence']:
                        continue
                    with self.subTest(platform=platform, event=event):
                        for state in STATES:
                            self.assertTrue(runs(gate.get('if'), context, state), state)
                        good = {name: {'result': 'success' if runs(jobs[name].get('if'), context) else 'skipped',
                                       'outputs': {}} for name in needed}
                        workspace = directory / f'{platform}-{event}'
                        nested = ('rest', 'store') if (platform, event) == ('macos', 'push') else ('',)
                        evidence = {f'evidence/{artifact}/{shard}/execution.json'.replace('//', '/')
                                    for artifact in ('first', 'second') for shard in nested}
                        for file in evidence:
                            (workspace / file).parent.mkdir(parents=True)
                            (workspace / file).touch()
                        (workspace / 'scripts').symlink_to(root / 'scripts')
                        log = workspace / 'verified'
                        env = {'PATH': path_with_python, 'VERIFIED': str(log), 'VERIFY_STATUS': '0'}
                        self.check_gate(gate, context, [(label, needs, 'failure') for label, needs in
                                                        broken_results(good)], workspace, **env)
                        self.assertFalse(log.exists())
                        self.check_gate(gate, context, [('good', good, 'success')], workspace, **env)
                        words = log.read_text().split()
                        self.assertEqual({word for word in words if word.endswith('execution.json')}, evidence)
                        self.assertEqual(self.verified_shards(words),
                                         'darwin' if (platform, event) == ('macos', 'pull_request') else 'all')
                        self.check_gate(gate, context, [('failed verify', good, 'failure')], workspace,
                                        **dict(env, VERIFY_STATUS='1'))
            _, _, job, contexts = self.convergence_job(['daemon/main.go'])
            verify = step_running(job, 'daemon-test-shards.py verify')
            for context, state in itertools.product(contexts, ('success', 'failure')):
                self.assertTrue(runs(verify.get('if'), context, state), state)
            for status in ('0', '1'):
                log = directory / f'convergence-{status}'
                result, _ = run_step(verify, context, directory, clean_environment() | {
                    'PATH': path_with_python, 'VERIFIED': str(log), 'VERIFY_STATUS': status})
                self.assertEqual(result.returncode, int(status))
                self.assertEqual(self.verified_shards(log.read_text().split()), 'darwin')
                self.assertIn('evidence/execution.json', log.read_text().split())

    def verified_shards(self, words):
        return words[words.index('--shards') + 1] if '--shards' in words else 'all'

    def convergence_job(self, paths):
        found = [job for labels in ((), ('approved',)) for job in pull_request_jobs(paths, labels=labels)
                 if job[0] == 'convergence-ci.yml']
        (file, name, job, _), _ = found
        contexts = [on_its_runner(job, context) for _, _, _, context in found]
        self.assertEqual([context['runner.environment'] for context in contexts], ['github-hosted', 'self-hosted'])
        return file, name, job, contexts

    def test_no_pull_request_job_names_the_self_hosted_runner(self):
        self.assertIn('pull_request', triggers(WORKFLOWS['pull-request.yml']))
        for file, workflow in WORKFLOWS.items():
            reachable = set(triggers(workflow)) - {'push', 'schedule'}
            with self.subTest(file=file):
                self.assertNotIn('pull_request_target', reachable)
                if 'push' in triggers(workflow) and any(map(names_self_hosted_runner, workflow['jobs'].values())):
                    self.assertIn(triggers(workflow)['push']['branches'], ('main', ['main']))
            inputs = (triggers(workflow).get('workflow_call') or {}).get('inputs') or {}
            switches = [name for name, spec in inputs.items() if spec['type'] == 'boolean']
            for name, spec in inputs.items():
                with self.subTest(file=file, input=name):
                    self.assertNotIn(SELF_HOSTED, str(spec.get('default')).lower())
            for name, job in workflow['jobs'].items():
                with self.subTest(file=file, job=name):
                    self.assertNotIn(SELF_HOSTED, json.dumps(job.get('with')).lower())
                    if reachable and names_self_hosted_runner(job):
                        events = reachable - {'workflow_call', 'workflow_dispatch'} | {'pull_request'}
                        for event, state, values in itertools.product(events, STATES, itertools.product(
                                (True, False), repeat=len(switches))):
                            given = dict(zip(switches, values))
                            self.assertFalse(runs(job.get('if'), called_context(file, event, given), state),
                                             (event, state, given))

    def test_only_a_fully_mapped_pull_request_narrows_the_scripts_suites(self):
        def shell_jobs(jobs):
            return {name: (job, context) for file, name, job, context in jobs
                    if file == 'scripts-ci.yml' and name != 'mac-installer'}
        stem = 'token-report'
        narrowed = shell_jobs(pull_request_jobs([f'scripts/{stem}.py']))
        self.assertEqual(set(narrowed), {'targeted'})
        job, context = narrowed['targeted']
        step = step_running(job, 'scripts/check.sh scripts syntax skill-mirrors shellcheck suites -- $SUITES')
        self.assertEqual(render(step['env']['SUITES'], context), f'test-mktemp-templates.sh test-{stem}.sh')
        for event, jobs in (('pull_request', pull_request_jobs(['scripts/check.sh'])),
                            ('push', push_jobs('scripts-ci.yml'))):
            with self.subTest(event=event):
                full = shell_jobs(jobs)
                self.assertEqual(set(full), {'test', 'trackercollect'})
                job, context = full['test']
                step = step_running(job, 'scripts/check.sh scripts suites')
                self.assertEqual([render(step['env']['SCRIPTS_SUITE_SHARD'], context | row)
                                  for row in matrix_rows(job)], [f'{shard}/6' for shard in range(1, 7)])

    def test_convergence_never_tests_a_cached_build_of_another_tree(self):
        file, _, job, contexts = self.convergence_job(['daemon/main.go', 'app/Package.swift'])
        context = contexts[0]
        macos_main = WORKFLOWS['daemon-ci.yml']['jobs']['macos-main']
        swift_writers = [WORKFLOWS['app-ci.yml']['jobs']['swift-build-cache'],
                         WORKFLOWS['swift-build-cache.yml']['jobs']['swift-build-cache']]
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            bin_directory = directory / 'bin'
            bin_directory.mkdir()
            stand_in(bin_directory, 'swift', '#!/bin/sh\necho "Apple Swift (swiftlang-6.4.2.1.9 clang-1)"\n')
            stand_in(bin_directory, 'xcodebuild', '#!/bin/sh\nprintf "Xcode 27.2\\nBuild version 27B52\\n"\n')
            stand_in(bin_directory, 'sw_vers', '#!/bin/sh\necho 27.2.1\n')
            repository = directory / 'repository'
            repository.mkdir()
            tree = commit_tree(repository, [{'daemon/go.mod': 'one', 'app/Package.swift': 'one'},
                                            {'daemon/go.mod': 'two', 'app/Package.swift': 'two'}])
            env = clean_environment() | {'PATH': str(bin_directory) + os.pathsep + os.environ['PATH']}
            images = {'github-hosted': 'macos27', 'self-hosted': 'self-hosted-macos-27.2.1'}

            def keys(reader_or_writer, path, context):
                image = {'ImageOS': images['github-hosted'] if context['runner.environment'] == 'github-hosted' else ''}
                outputs = {}
                for step in cache_steps(reader_or_writer, path):
                    key = step['with']['key']
                    for name in set(re.findall(r'steps\.([\w-]+)\.outputs', key)):
                        source = step_with_id(reader_or_writer, name)
                        if 'run' in source:
                            result, found = run_step(source, context, repository, env | image)
                            self.assertEqual(result.returncode, 0, result.stderr)
                            outputs |= {f'steps.{name}.outputs.{k}': v for k, v in found.items()}
                    key = render(key, context | outputs)
                    if 'id' in step:
                        outputs[f'steps.{step["id"]}.outputs.cache-primary-key'] = key
                    yield key

            harness, = cache_steps(job, '.convergence-harness')
            self.assertNotIn('restore-keys', harness['with'])
            read, = keys(job, '.convergence-harness', context)
            written = set(keys(macos_main, '.convergence-harness', context))
            self.assertEqual(written, {read})
            self.assertTrue(read.endswith('-' + tree('daemon')), read)
            bundle, = cache_steps(job, 'app/.build')
            users = [(job, each) for each in contexts] + [
                (writer, on_its_runner(writer, event_context('push'))) for writer in swift_writers]
            for user, each in users:
                for key in keys(user, 'app/.build', each):
                    self.assertTrue(key.endswith('-' + tree('app')), key)
                    for part in (images[each['runner.environment']], '27B52', 'swiftlang-6.4.2.1.9'):
                        self.assertIn(f'-{part}-', key)

        def exact_hit(step):
            return f'steps.{step["id"]}.outputs.cache-hit'

        def values(name, scope):
            found = [env[name] for env in environments(file, job) if name in env]
            self.assertTrue(found, name)
            return {bool(render(value, scope)) for value in found}

        self.assertEqual(cache_writers('.convergence-harness', ''), [macos_main])
        self.assertCountEqual(cache_writers('app/.build', re.match(r'[\w-]+', bundle['with']['key'])[0]), swift_writers)
        for writer, path, command in ((macos_main, '.convergence-harness', 'go build'),
                                      *((each, 'app/.build', 'swift build') for each in swift_writers)):
            build = step_running(writer, command)
            steps = cache_steps(writer, path)
            self.assertFalse([step for step in steps if 'restore-keys' in step['with']])
            lookup, save = steps
            self.assertTrue(save['uses'].startswith('actions/cache/save@'))
            self.assertLess(writer['steps'].index(build), writer['steps'].index(save))
            for hit in ('true', 'false', ''):
                scope = on_its_runner(writer, event_context('push')) | {exact_hit(lookup): hit}
                with self.subTest(writer=writer.get('name'), hit=hit):
                    self.assertLessEqual(runs(save.get('if'), scope), runs(build.get('if'), scope))
                    self.assertFalse(runs(save.get('if'), scope, 'failure'))
        for each, harness_hit, bundle_hit, app_tests in itertools.product(
                contexts, ('true', 'false', ''), ('true', 'false', ''), (True, False)):
            scope = each | {exact_hit(harness): harness_hit, exact_hit(bundle): bundle_hit,
                            'inputs.app_tests': app_tests}
            with self.subTest(runner=each['runner.environment'], harness=harness_hit, bundle=bundle_hit,
                              app_tests=app_tests):
                self.assertEqual(values('CONVERGENCE_HARNESS', scope), {harness_hit == 'true'})
                self.assertEqual(values('EPHEMERAL_FREESIDED', scope), {harness_hit == 'true'})
                self.assertEqual(values('CONVERGENCE_SKIP_BUILD', scope), {bundle_hit == 'true' and not app_tests})
                self.assertEqual(values('CONVERGENCE_ALL_TESTS', scope), {app_tests})
        convergence, ephemeral = (step_running(job, 'scripts/check.sh ' + suite)
                                  for suite in ('convergence', 'app ephemeral'))
        for step, each in itertools.product((convergence, ephemeral), contexts):
            self.assertTrue(runs(step.get('if'), each))
        order = [job['steps'].index(step) for step in (bundle, convergence, ephemeral)]
        self.assertEqual(order, sorted(order))
        build_variables = {'GOFLAGS', 'CGO_ENABLED', 'GOEXPERIMENT', 'GOTOOLCHAIN', 'GOARCH', 'GOOS', 'GOAMD64',
                           'GOARM64'}
        build_choices = {'CONVERGENCE_HARNESS', 'CONVERGENCE_SKIP_BUILD', 'EPHEMERAL_FREESIDED'}
        for workflow in ('daemon-ci.yml', 'convergence-ci.yml'):
            for name, each in WORKFLOWS[workflow]['jobs'].items():
                if name != 'linux-lint':
                    with self.subTest(file=workflow, job=name):
                        self.assertFalse([build_variables & set(env) for env in environments(workflow, each)
                                          if build_variables & set(env)])
                        assigned = {name for step in each.get('steps', []) for name in
                                    re.findall(r'\b([A-Z_0-9]+)=', step.get('run', ''))}
                        self.assertFalse((build_variables | build_choices) & assigned)
        no_debug_info, = {bool(render(env['CONVERGENCE_NO_DEBUG_INFO'], context)) for env in environments(file, job)
                          if 'CONVERGENCE_NO_DEBUG_INFO' in env} or {False}
        for each in swift_writers:
            command, = re.findall(r'(?m)^ *bash \S*/swift-fixed-env\.sh swift build (.*)$',
                                  shell_commands(step_running(each, 'swift build')['run']))
            self.assertEqual(sorted(shlex.split(command)), convergence_bundle_flags(no_debug_info))
        writer = go_builds('\n'.join(step.get('run', '') for step in macos_main['steps']))
        fallback = [go_builds((root / 'scripts' / name).read_text())
                    for name in ('run-convergence.sh', 'run-ephemeral-client.sh')]
        self.assertEqual([set(builds) for builds in fallback], [{'./cmd/freeside-signet-dev'}, {'./cmd/freesided'}])
        self.assertEqual(writer, fallback[0] | fallback[1])

    def test_only_macos_pull_request_jobs_skip_the_linux_cross_compiles(self):
        def native_only(jobs):
            return {(file, name): bool(render((step.get('env') or {}).get('DAEMON_BUILD_NATIVE_ONLY'), context))
                    for file, name, job, context in jobs
                    for step in steps_running(job, 'scripts/check.sh daemon build') if runs(step.get('if'), context)}
        linux = {('daemon-ci.yml', 'linux-build'): False}
        for labels in ((), ('approved',)):
            with self.subTest(labels=labels):
                self.assertEqual(native_only(pull_request_jobs(['daemon/main.go'], labels=labels)),
                                 linux | {('convergence-ci.yml', 'convergence'): True})
                self.assertEqual(native_only(pull_request_jobs(['daemon/main.go', 'app/Package.swift'],
                                                               labels=labels)),
                                 linux | {('daemon-ci.yml', 'macos-tests'): True})
        self.assertEqual(native_only(push_jobs('daemon-ci.yml')), linux | {('daemon-ci.yml', 'macos-main'): False})
        for file, workflow in WORKFLOWS.items():
            self.assertNotIn('DAEMON_BUILD_NATIVE_ONLY', json.dumps([workflow.get('env'), *(
                job.get('env') for job in workflow['jobs'].values())]), file)

    def test_failed_swift_format_gate_fails_the_app_pull_request(self):
        _, _, job, contexts = self.convergence_job(['app/Package.swift'])
        context = contexts[0]
        start = step_running(job, 'scripts/check.sh app format')
        outcome = f'steps.{start["id"]}.outcome'
        collect, = (step for step in job['steps'] if outcome in str(step.get('if')))
        self.assertLess(job['steps'].index(start), job['steps'].index(collect))
        for each in contexts:
            self.assertTrue(runs(start.get('if'), each))
            for state in ('success', 'failure'):
                self.assertTrue(runs(collect.get('if'), each | {outcome: 'success'}, state), state)
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            sources = [directory / 'app' / name for name in
                       ('.swift-format', 'Package.swift', 'Sources/A.swift', 'Tests/B.swift', 'Apps/C.swift')]
            for name in ('bin', 'scripts', 'app/Sources', 'app/Tests', 'app/Apps'):
                (directory / name).mkdir(parents=True)
            stand_in(directory / 'bin', 'xcrun', '''#!/usr/bin/env python3
import os, sys
from pathlib import Path
for name in sys.argv[1:]:
    if Path(name).name == os.environ['DRIFT']:
        Path(name).write_text('formatted\\n')
''')
            stand_in(directory / 'bin', 'sleep', '#!/bin/sh\nexec /bin/sleep 0.05\n')
            stand_in(directory / 'scripts', 'check.sh', 'exit "$LINT_STATUS"\n')
            for source in sources:
                source.write_text('source\n')
            env = clean_environment() | {'PATH': str(directory / 'bin') + os.pathsep + os.environ['PATH']}
            drifts = [(f'drift-{source.name}', '0', source.name, 1) for source in sources[1:]]
            for label, lint, drift, expected in (('clean', '0', '', 0), ('lint', '1', '', 1), *drifts):
                with self.subTest(gate=label):
                    (directory / label).mkdir()
                    given = env | {'RUNNER_TEMP': str(directory / label), 'LINT_STATUS': lint, 'DRIFT': drift}
                    result, _ = run_step(start, context, directory, given)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    result, _ = run_step(collect, context, directory, given)
                    self.assertEqual(result.returncode, expected, result.stdout + result.stderr)
                    self.assertEqual({source.read_text() for source in sources}, {'source\n'})
            log, = (directory / 'clean').glob('*/log')
            unfinished = directory / 'unfinished' / log.parent.name
            unfinished.mkdir(parents=True)
            (unfinished / 'log').touch()
            result, _ = run_step(collect, context, directory, env | {'RUNNER_TEMP': str(unfinished.parent)},
                                 'seq() { echo 1; }\n')
            self.assertNotEqual(result.returncode, 0)

    def test_background_daemon_checks_decide_the_daemon_only_pull_request(self):
        _, _, job, contexts = self.convergence_job(['daemon/main.go'])
        start = step_running(job, 'scripts/check.sh daemon test')
        self.assertIs(start, step_running(job, 'scripts/check.sh daemon build'))
        outcome = f'steps.{start["id"]}.outcome'
        collect, = (step for step in job['steps'] if outcome in str(step.get('if')))
        bundle, = cache_steps(job, 'app/.build')
        upload, = (step for step in job['steps'] if (step.get('with') or {}).get('path') == 'evidence/')
        order = [start, bundle, *(step_running(job, command) for command in
                                  ('scripts/check.sh convergence', 'scripts/check.sh app ephemeral')),
                 collect, step_running(job, 'daemon-test-shards.py verify'), upload]
        positions = [job['steps'].index(step) for step in order]
        self.assertEqual(positions, sorted(positions))
        for each, state in itertools.product(contexts, ('success', 'failure')):
            self.assertTrue(runs(collect.get('if'), each | {outcome: 'success'}, state), state)
            self.assertTrue(runs(upload.get('if'), each, state), state)
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            (directory / 'scripts').mkdir()
            stand_in(directory / 'scripts', 'check.sh', '''
echo "ran $*"
until [ -e "$RELEASE" ]; do /bin/sleep 0.02; done
case $2 in
  build) exit "$BUILD_STATUS" ;;
  test) [ "$TEST_STATUS" != dies ] || kill -9 "$PPID"; exit "$TEST_STATUS" ;;
esac
''')
            cases = (('passes', '0', '0', 0), ('failed-build', '7', '0', 1), ('failed-test', '0', '7', 1),
                     ('never-reports', '0', 'dies', 1))
            each = contexts[0]
            for overlaps, (label, build, test, expected) in itertools.product((True, False), cases):
                with self.subTest(checks=label, overlaps=overlaps):
                    scratch = directory / f'{label}-{overlaps}'
                    scratch.mkdir()
                    release = scratch / 'release'
                    given = clean_environment() | {'RUNNER_TEMP': str(scratch), 'RELEASE': str(release),
                                                   'BUILD_STATUS': build, 'TEST_STATUS': test}
                    switched = start | {'env': start['env'] | {'OVERLAP': '1' if overlaps else ''}}
                    with ThreadPoolExecutor(1) as pool:
                        started = pool.submit(run_step, switched, each, directory, given)
                        if overlaps:
                            result, _ = started.result(timeout=30)
                            self.assertFalse(list(scratch.glob('*/status')))
                        else:
                            time.sleep(0.2)
                            self.assertFalse(started.done())
                        release.touch()
                        result, _ = started.result(timeout=30)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    if not overlaps:
                        self.assertIn('ran daemon build', result.stdout)
                        self.assertEqual(len(list(scratch.glob('*/status'))), label != 'never-reports')
                    polls = 3 if label == 'never-reports' else 600
                    result, _ = run_step(collect, each, directory, given,
                                         f'sleep() {{ /bin/sleep 0.05; }}\nseq() {{ echo {{1..{polls}}}; }}\n')
                    self.assertEqual(result.returncode, expected, result.stdout + result.stderr)
                    self.assertIn('ran daemon build', result.stdout)
                    self.assertEqual('ran daemon test' in result.stdout, label != 'failed-build')

    def test_gocache_backdate_and_trim_removes_unused_entries_and_keeps_warm_hits(self):
        go = shutil.which('go')
        if go is None:
            self.skipTest('go not on PATH')
        jobs = WORKFLOWS['daemon-ci.yml']['jobs']
        pairs = {tuple(step['run'] for step in jobs[name]['steps'] if 'JOB_START' in (step.get('env') or {}))
                 for name in ('linux-build', 'linux-tests', 'macos-main')}
        for backdate_script, trim_script in pairs:
            with self.subTest(trim=trim_script):
                self.check_backdate_and_trim(go, backdate_script, trim_script)

    def check_backdate_and_trim(self, go, backdate_script, trim_script):
        def depth2_entries(cache_dir):
            found = set()
            for bucket in cache_dir.iterdir():
                if bucket.is_dir():
                    for item in bucket.iterdir():
                        found.add(f'{bucket.name}/{item.name}')
            return found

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

    def test_helper_and_weight_only_changes_select_daemon(self):
        for changed, expected in [('scripts/daemon-test-shards.py', 'true'),
                                  ('scripts/daemon-test-shards.json', 'true'),
                                  ('scripts/ci-run-durations.sh', 'false')]:
            with self.subTest(changed=changed):
                self.assertEqual(select_components([changed])['daemon'], expected)

    def test_select_routes_in_repo_approved_and_rework_prs_to_fleet_mini(self):
        for head_repo, labels, expected in [
            (REPOSITORY, ['approved'], SELF_HOSTED),
            (REPOSITORY, ['needs-rework'], SELF_HOSTED),
            (REPOSITORY, ['bug', 'approved'], SELF_HOSTED),
            (REPOSITORY, [], 'xcode-27'),
            (REPOSITORY, ['bug'], 'xcode-27'),
            ('attacker/freeside', ['approved'], 'xcode-27'),
            ('attacker/freeside', ['needs-rework'], 'xcode-27'),
            ('', ['approved'], 'xcode-27'),
        ]:
            with self.subTest(head_repo=head_repo, labels=labels):
                jobs = pull_request_jobs(['daemon/main.go', 'app/Package.swift', 'scripts/test-install-mac-app.sh'],
                                         head_repo=head_repo, labels=labels)
                runners = {(file, name): runner_label(job, context) for file, name, job, context in jobs}
                self.assertEqual({runner for runner in runners.values() if not runner.startswith('ubuntu')}, {expected})
                self.assertLessEqual({'daemon-ci.yml', 'app-ci.yml', 'scripts-ci.yml', 'convergence-ci.yml'},
                                     {file for (file, _), runner in runners.items() if runner == expected})
        self.assertEqual(select_components(['daemon/main.go'], PR_LABELS='not-json')['macos_runner'], 'xcode-27')

    def test_macos_main_wait_yields_and_fails_open(self):
        step, = WORKFLOWS['daemon-ci.yml']['jobs']['macos-main-wait']['steps']
        script = step['run']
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
        listed = ['module/a', 'module/internal/signet', 'module/b', 'module/internal/store',
                  'module/internal/engine', 'module/internal/publish', 'module/cmd/freesided', 'module/c',
                  'module/internal/observe', 'module/internal/cordon', 'module/internal/daemoncompose']
        hinted = ['module/cmd/freesided', 'module/internal/store', 'module/internal/publish',
                  'module/internal/engine', 'module/internal/daemoncompose', 'module/internal/signet',
                  'module/internal/cordon', 'module/internal/observe']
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
            own = {freesided, store, engine, publish, daemoncompose, signet, cordon}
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
                kind, count = (selection[selection.index(flag) + 1] for flag in ('--kind', '--count'))
                child = dict(env, SHARD_NO_LIST='yes') if kind != 'integration' and count == '1' else env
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
            for selection in [('integration', '0', '2'), ('integration', '3', '2'), ('freesided', '3', '2'),
                              ('rest', '1', '2'), ('signet-cordon', '1', '2')]:
                with self.subTest(selection=selection):
                    self.assertEqual(call('--kind', selection[0], '--index', selection[1], '--count', selection[2]), 1)
            env['SHARD_EXECUTE'] = 'yes'
            for goflags, kind in itertools.product(('-run=TestA', '-trimpath --skip TestA', '-test.list=.'),
                                                   ('rest', 'store', 'signet-cordon')):
                with self.subTest(goflags=goflags, kind=kind):
                    env['GOFLAGS'] = goflags
                    self.assertEqual(call('--kind', kind, '--index', '1', '--count', '1'), 1)
            env['GOFLAGS'] = '-p=2 -trimpath -runner=x'
            self.assertEqual(call('--kind', 'rest', '--index', '1', '--count', '1'), 0)
            del env['GOFLAGS']
            reports = []
            for kind, index, count in [('rest', 1, 1), ('store', 1, 1), ('engine', 1, 1), ('publish', 1, 1),
                                       ('daemoncompose', 1, 1), ('signet-cordon', 1, 1),
                                       ('freesided', 1, 2), ('freesided', 2, 2),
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
            self.assertEqual([shards.read_json(r)['goflags'] for r in reports], ['-p=6'] + [''] * 9)
            self.assertEqual(shards.read_json(reports[0])['commands'],
                             [[str(fake), 'test', '-json', '-count=1', 'module/rest']])
            self.assertEqual(shards.read_json(reports[0].parent / 'inventory.json'), {'module/rest': ['TestRest']})
            whole_shards = [(reports[1], [store], 'store'), (reports[2], [engine], 'engine'),
                            (reports[3], [publish], 'publish'), (reports[4], [daemoncompose], 'daemoncompose'),
                            (reports[5], [signet, cordon], 'signet-cordon')]
            for report, packages, _ in whole_shards:
                self.assertEqual(shards.read_json(report.parent / 'inventory.json'),
                                 {package: inventory[package] for package in packages})
                self.assertEqual(shards.read_json(report)['commands'],
                                 [[str(fake), 'test', '-json', '-count=1', *packages]])
            halves = reports[6:8]
            ran = [shards.read_json(report)['inventory'][freesided] for report in halves]
            self.assertTrue(all(ran))
            self.assertEqual(sorted(sum(ran, [])), inventory[freesided])
            for report, names in zip(halves, ran):
                self.assertEqual(shards.read_json(report.parent / 'inventory.json'),
                                 {freesided: inventory[freesided]})
                self.assertEqual(shards.read_json(report.parent / 'partition.json'),
                                 {'kind': 'freesided', 'count': 2, 'split': ran})
                self.assertEqual(shards.read_json(report)['commands'],
                                 [[str(fake), 'test', '-json', '-count=1', '-run', shards.run_pattern(names),
                                   freesided]])
            owned = [(package, name) for _, packages, name in whole_shards for package in packages]
            for own, name in owned + [(freesided, 'freesided')]:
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
                shards.verify_reports(reports[:8], 'rest')
                shards.verify_reports(reports[8:], 'integration')
                for missing_index in range(6):
                    with self.subTest(missing_index=missing_index), \
                            self.assertRaisesRegex(ValueError, 'missing or unexpected shard kind'):
                        shards.verify_reports(reports[:missing_index] + reports[missing_index + 1:])
                for missing_index, name in ((6, 'freesided'), (7, 'freesided'), (8, 'integration')):
                    with self.subTest(missing_index=missing_index), \
                            self.assertRaisesRegex(ValueError, f'missing, duplicate, or unexpected {name} shard'):
                        shards.verify_reports(reports[:missing_index] + reports[missing_index + 1:])
                with self.assertRaisesRegex(ValueError, 'missing or unexpected shard kind: freesided'):
                    shards.verify_reports(reports[:6] + reports[8:])
                for repeated in (reports[1], halves[1]):
                    with self.assertRaisesRegex(ValueError, 'duplicate shard evidence in one attempt'):
                        shards.verify_reports(reports + [repeated])
                shutil.copytree(halves[1].parent, directory / 'altered')
                altered = directory / 'altered/execution.json'
                altered_partition = altered.parent / 'partition.json'
                saved_half, saved_partition = altered.read_text(), altered_partition.read_text()
                def alter(**fields):
                    altered.write_text(json.dumps(json.loads(saved_half) | fields))
                for index in (0, 3):
                    alter(index=index)
                    with self.subTest(extra_index=index), \
                            self.assertRaisesRegex(ValueError, 'missing, duplicate, or unexpected freesided shard'):
                        shards.verify_reports(reports + [altered])
                alter(count=3)
                with self.assertRaisesRegex(ValueError, 'freesided shards disagree about their count'):
                    shards.verify_reports(reports[:7] + reports[8:] + [altered])
                swapped = {freesided: ran[0]}
                alter(inventory=swapped)
                with self.assertRaisesRegex(ValueError, 'stale or incorrect assignment'):
                    shards.verify_reports(reports[:7] + reports[8:] + [altered])
                altered_partition.write_text(json.dumps(json.loads(saved_partition) | {'split': ran[::-1]}))
                with self.assertRaisesRegex(ValueError, 'inconsistent freesided shard partitions'):
                    shards.verify_reports(reports[:7] + reports[8:] + [altered])
                altered.write_text(saved_half)
                for fields in ({'split': [ran[0], ran[0]]}, {'split': [ran[1][:1], ran[1]]}):
                    altered_partition.write_text(json.dumps(json.loads(saved_partition) | fields))
                    with self.subTest(fields=fields), \
                            self.assertRaisesRegex(ValueError, 'cover each discovered family exactly once'):
                        shards.verify_reports(reports[:7] + reports[8:] + [altered])
                for fields in ({'kind': 'store'}, {'count': 3}, {'split': [inventory[freesided]]}):
                    altered_partition.write_text(json.dumps(json.loads(saved_partition) | fields))
                    with self.subTest(fields=fields), \
                            self.assertRaisesRegex(ValueError, 'invalid freesided partition'):
                        shards.verify_reports(reports[:7] + reports[8:] + [altered])
                saved_whole = reports[5].read_text()
                reports[5].write_text(json.dumps(json.loads(saved_whole) | {'count': 2}))
                with self.assertRaisesRegex(ValueError, 'invalid signet-cordon shard count'):
                    shards.verify_reports(reports)
                reports[5].write_text(saved_whole)
                with self.assertRaisesRegex(ValueError, 'missing or unexpected shard kind'):
                    shards.verify_reports(reports[1:2], 'rest')
                with self.assertRaisesRegex(ValueError, 'missing or unexpected shard kind'):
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
                    shards.verify_reports(reports[:8], 'rest')
                rest_inventory.write_text(saved_inventory)
                reports[0].write_text(json.dumps(dict(json.loads(saved_report), goflags='-skip=TestRest')))
                with self.assertRaisesRegex(ValueError, 'GOFLAGS filtered'):
                    shards.verify_reports(reports[:8], 'rest')
                reports[0].write_text(saved_report)
                saved_packages = (reports[0].parent / 'packages.json').read_text()
                for report, _, name in whole_shards:
                    own_inventory = report.parent / 'inventory.json'
                    saved_inventory, saved_report = own_inventory.read_text(), report.read_text()
                    own_inventory.write_text(json.dumps(dict(json.loads(saved_inventory), **{'module/rest': ['TestRest']})))
                    with self.assertRaisesRegex(ValueError, f'{name} shard omitted'):
                        shards.verify_reports(reports)
                    emptied = {package: [] for package in json.loads(saved_inventory)}
                    own_inventory.write_text(json.dumps(emptied))
                    report.write_text(json.dumps(json.loads(saved_report) | {'inventory': emptied}))
                    with self.assertRaisesRegex(ValueError, f'{name} inventory differs from raw events'):
                        shards.verify_reports(reports)
                    own_inventory.write_text(saved_inventory)
                    report.write_text(json.dumps(json.loads(saved_report) | {'goflags': '-skip=TestRest'}))
                    with self.assertRaisesRegex(ValueError, f"GOFLAGS filtered the {name} shard"):
                        shards.verify_reports(reports)
                    report.write_text(saved_report)
                for own, name in owned + [(freesided, 'freesided')]:
                    for each in reports:
                        (each.parent / 'packages.json').write_text(json.dumps([p for p in inventory if p != own]))
                    with self.assertRaisesRegex(ValueError, f'missing or ambiguous {name} package'):
                        shards.verify_reports(reports)
                    for each in reports:
                        (each.parent / 'packages.json').write_text(saved_packages)
                verify = [sys.executable, str(path), 'verify']
                self.assertEqual(subprocess.run(verify + ['--shards', 'rest'] + list(map(str, reports[:8])),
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
                                      ['rest', engine], ['rest', daemoncompose], ['rest', signet],
                                      ['rest', cordon], ['rest', 'module/rest'], ['rest', 'module/other']]
                                     if cordoned else
                                     [['rest', 'module/rest'], ['rest', freesided], ['rest', store],
                                      ['rest', engine], ['rest', publish], ['rest', daemoncompose],
                                      ['rest', signet], ['rest', cordon], ['rest', 'module/other']])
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
            missing_family = dict(data, **{'module/internal/runnerio':
                                           [n for n in data['module/internal/runnerio']
                                            if n != 'TestComposeClaudeInstructionsUsesRootedPaths']})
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
                with self.assertRaisesRegex(ValueError, 'missing or unexpected shard kind: rest'):
                    shards.verify_reports(reports[:2], 'darwin', directory)
                with self.assertRaisesRegex(ValueError, 'missing or unexpected shard kind: integration'):
                    shards.verify_reports([reports[0], reports[2]], 'darwin', directory)
                # A full-coverage gate never accepts the darwin selection.
                with self.assertRaisesRegex(ValueError, 'missing or unexpected shard kind: .*darwin'):
                    shards.verify_reports(reports)
                discovered = darwin / 'inventory.json'
                saved = discovered.read_text()
                discovered.write_text(json.dumps(dict(json.loads(saved), **{'module/internal/runnerio':
                                      missing_family['module/internal/runnerio']})))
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


unittest.main(argv=['shard-regressions'], verbosity=2)
PY
