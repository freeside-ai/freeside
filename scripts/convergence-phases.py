#!/usr/bin/env python3
"""Phase medians of the convergence job on pull requests (#3290).

Usage, from the repository root:

    python3 -I scripts/convergence-phases.py [--jobs N] [--scan M] [--created RANGE]
        [--daemon-only] [--pool fleet-mini|xcode-27]

Reads the latest M pull request runs (default 200) through
`scripts/ci-run-durations.sh "pull request" --all-branches`, keeps the
newest N (default 20) successful convergence jobs that ran the app suites,
and prints one row per job and then the median, minimum, maximum, and sample
count of each phase. RANGE is a `gh run list --created` range, such as
2026-11-11..2026-11-16. `--pool` keeps one macOS runner pool's jobs. Requires
authenticated gh and jq.

App runs only, unless `--daemon-only` is given. The convergence job runs the app suites only when its caller
sets `app_tests`, and the step `Verify pinned swift-format version` runs only
then: a job counts when that step concluded `success`, not `skipped`. Mixing
the two kinds would report neither (778 s against 153 s at the 2026-11-16
audit).

Phases. Job total is the job's seconds from the jobs API. Setup is the sum of
the job's non-skipped steps before `Run the convergence pass
(scripts/check.sh)`. Inside that step each phase runs from one line's
timestamp in the job log to the next (`gh run view --job ID --log`):

    harness   `##[group]Run bash scripts/check.sh convergence` to `harness ready: api=`
    loading   each `running: swift build` to its `Building for `, summed
    build     each `Building for ` to its `Build complete!`, summed
    clone     the last `Build complete!` to `cloned app/.build K times in`, or
              `linked app/.build into K slice scratch paths in`
    tests     the first `HH:MM:SS starting: ` to `HH:MM:SS all runs finished`

`run-convergence.sh` builds in two `swift build` steps since #4348, the
libraries and then the test targets, so a log holds one or two groups of the
three build lines; the two build phases sum over the groups.

The harness phase starts at the step's own group line, so it holds the
harness build whether or not the log prints `building freeside-signet-dev`.
Every log since the screenshot slices (7823db061, 2026-10-25) carries these
lines, and an older log fails on the missing clone line; `run-convergence.sh`
prints no timing line of its own.

Process rows are test time, not wall time. `run-convergence.sh` prints the
main process's log and each screenshot slice's log only after all of them
finish (`==> main.log <==`, `==> shard-I.log <==`), so their line timestamps
are print times. Main and slice I are each the sum of that log's
`Test run with ... passed after S seconds.` lines. They leave out `swift test`
startup, so they don't sum to the test phase, which is wall time.

`--daemon-only` measures the other kind: a successful first-attempt job that
ran the darwin shard and whose swift-format step was skipped. Since #5053 one
step starts the daemon build and the darwin shard, so `daemon build` and
`darwin` are the seconds that `Collect the daemon checks` prints for them.
While that workflow's OVERLAP is set they run beside the Swift steps, and the
phases don't add up to the total. An older job ran each as its own step
(`Test daemon darwin 1/1 (scripts/check.sh)`), so they are those steps'
seconds. Setup leaves the daemon steps out, and `ephemeral` is its step's
seconds, in both. Harness, loading, and build keep the boundaries above, and
tests runs from `running: swift test ` to `PASS: convergence run`. A job that
restored an exact Swift build runs no `swift build`, so its loading and build
stay empty and count in no median. A run whose later attempt is the latest has no
first-attempt rows, so it isn't measured.

Fails loudly, exit 1: fewer than N qualifying jobs, a missing or repeated
marker, build lines that don't form whole groups, timestamps out of phase
order, a process log with no passing summary, slice logs not numbered 0 to
K-1, or a failed test run or `run-convergence:` error line. It never reports
a short or missing phase.
"""

import argparse
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime
import re
import statistics
import subprocess
import sys

REPOSITORY = 'freeside-ai/freeside'
JOB = 'convergence / convergence (real daemon + Swift client)'
APP_STEP = 'Verify pinned swift-format version'
PASS_STEP = 'Run the convergence pass (scripts/check.sh)'
OVERLAPPED_STEP_PHASES = {'ephemeral': 'Run the ephemeral client suite (scripts/check.sh)'}
SEQUENTIAL_STEP_PHASES = {'daemon build': 'Build daemon (scripts/check.sh)',
                          **OVERLAPPED_STEP_PHASES,
                          'darwin': 'Test daemon darwin 1/1 (scripts/check.sh)'}
START_STEP = 'Start the daemon checks (scripts/check.sh)'
COLLECT_STEP = 'Collect the daemon checks'
BACKGROUND_SECONDS = {'daemon build': re.compile(r'daemon build: (\d+) s$'),
                      'darwin': re.compile(r'daemon test: (\d+) s$')}
POOLS = ('fleet-mini', 'xcode-27')

HARNESS_AND_BUILD = [
    ('step', re.compile(r'##\[group\]Run bash scripts/check\.sh convergence$')),
    ('ready', re.compile(r'harness ready: api=')),
    ('build_command', re.compile(r'running: swift build ')),
    ('compiling', re.compile(r'Building for ')),
    ('built', re.compile(r'Build complete!')),
]
MARKERS = HARNESS_AND_BUILD + [
    ('cloned', re.compile(r'(?:cloned app/\.build (\d+) times|linked app/\.build into (\d+) slice scratch paths) in ')),
    ('starting', re.compile(r'\d\d:\d\d:\d\d starting: ')),
    ('finished', re.compile(r'\d\d:\d\d:\d\d all runs finished$')),
]
DAEMON_MARKERS = HARNESS_AND_BUILD + [
    ('testing', re.compile(r'running: swift test ')),
    ('passed', re.compile(r'PASS: convergence run$')),
]
PHASE_OF = {'step': 'harness', 'ready': 'harness', 'build_command': 'loading', 'compiling': 'loading',
            'built': 'build', 'cloned': 'clone', 'starting': 'tests', 'finished': 'tests',
            'testing': 'tests', 'passed': 'tests'}
BUILD_STEP = ('build_command', 'compiling', 'built')
REPEATING = set(BUILD_STEP) | {'starting'}
SECTION = re.compile(r'==> (main|shard-\d+)\.log <==$')
PASSED = re.compile(r'✔ Test run with .* passed after ([0-9.]+) seconds')
FAILED = re.compile(r'✘ Test run with |run-convergence: ')
STAMP = re.compile(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?Z ?(.*)$')


class LogError(ValueError):
    pass


def log_text(raw):
    """Strip `gh run view --log`'s job and step columns from each line."""
    lines = []
    for line in raw.splitlines():
        fields = line.split('\t', 2)
        lines.append(fields[2] if len(fields) == 3 else line)
    if lines:
        lines[0] = lines[0].lstrip('\ufeff')
    return lines


def stamped(line):
    """(seconds since the epoch, text) of one log line, or None if unstamped."""
    match = STAMP.match(line.lstrip('\ufeff'))
    if not match:
        return None
    # GitHub writes seven fractional digits; datetime takes at most six.
    fraction = (match.group(2) or '')[:6].ljust(6, '0')
    when = datetime.fromisoformat(match.group(1) + '.' + fraction + '+00:00')
    return when.timestamp(), match.group(3)


def stamped_entries(lines):
    entries = [entry for entry in map(stamped, lines) if entry]
    for _, text in entries:
        if FAILED.match(text):
            raise LogError(f'failed run: {text}')
    return entries


def find_markers(entries, markers, build_required=True):
    found, previous = {}, None
    for name, pattern in markers:
        hits = [(when, pattern.match(text)) for when, text in entries if pattern.match(text)]
        found[name] = hits
        phase = PHASE_OF[name]
        if not hits:
            if name in BUILD_STEP and not build_required:
                continue
            raise LogError(f'phase {phase!r}: missing marker {name!r}')
        if len(hits) > 1 and name not in REPEATING:
            raise LogError(f'phase {phase!r}: marker {name!r} appears {len(hits)} times')
        if previous is not None and hits[0][0] < previous:
            raise LogError(f'phase {phase!r}: timestamps go backward at marker {name!r}')
        previous = hits[-1][0] if name == 'built' else hits[0][0]
    steps = len(found['build_command'])
    for name in BUILD_STEP[1:]:
        if len(found[name]) != steps:
            raise LogError(f'phase {PHASE_OF[name]!r}: marker {name!r} appears {len(found[name])} times '
                           f'for {steps} swift build commands')
    build_times = [found[name][i][0] for i in range(steps) for name in BUILD_STEP]
    if build_times != sorted(build_times):
        raise LogError("phase 'build': timestamps go backward between swift build steps")
    return found


def span(found, start, end):
    return sum(last[0] - first[0] for first, last in zip(found[start], found[end]))


def background_phases(texts):
    phases = {}
    for phase, pattern in BACKGROUND_SECONDS.items():
        seconds = {match.group(1) for match in map(pattern.match, texts) if match}
        if len(seconds) != 1:
            raise LogError(f'phase {phase!r}: printed seconds are {sorted(seconds)}, need one value')
        phases[phase] = float(seconds.pop())
    return phases


def parse_daemon_log(lines, overlapped=False):
    entries = stamped_entries(lines)
    texts = [text for _, text in entries]
    (_, step), (_, passed) = HARNESS_AND_BUILD[0], DAEMON_MARKERS[-1]
    start = next((i for i, text in enumerate(texts) if step.match(text)), 0)
    end = next((i for i, text in enumerate(texts) if passed.match(text)), len(texts))
    live = entries[start:end + 1]
    found = find_markers(live, DAEMON_MARKERS, build_required=False)
    if not any(PASSED.match(text) for _, text in live):
        raise LogError('no passing test run summary')
    result = {'harness': span(found, 'step', 'ready'), 'tests': span(found, 'testing', 'passed')}
    if found['build_command']:
        result.update(loading=span(found, 'build_command', 'compiling'), build=span(found, 'compiling', 'built'))
    if overlapped:
        result.update(background_phases(texts))
    return result


def parse_log(lines):
    entries = stamped_entries(lines)
    first_section = next((i for i, (_, text) in enumerate(entries) if SECTION.match(text)), len(entries))
    live, printed = entries[:first_section], entries[first_section:]
    found = find_markers(live, MARKERS)
    slices = int(found['cloned'][0][1].group(1) or found['cloned'][0][1].group(2))
    if len(found['starting']) != slices + 1:
        raise LogError(f"phase 'tests': {len(found['starting'])} processes started for {slices} slices")

    result = {
        'harness': span(found, 'step', 'ready'),
        'loading': span(found, 'build_command', 'compiling'),
        'build': span(found, 'compiling', 'built'),
        'clone': found['cloned'][0][0] - found['built'][-1][0],
        'tests': found['finished'][0][0] - found['starting'][0][0],
    }

    sums, current = {}, None
    for _, text in printed:
        header = SECTION.match(text)
        if header:
            current = header.group(1)
            if current in sums:
                raise LogError(f'log {current}.log printed twice')
            sums[current] = []
            continue
        passed = PASSED.match(text)
        if passed and current:
            sums[current].append(float(passed.group(1)))
    expected = ['main'] + [f'shard-{i}' for i in range(slices)]
    if sorted(sums) != sorted(expected):
        raise LogError(f'process logs {sorted(sums)} are not {expected}')
    for name in expected:
        if not sums[name]:
            raise LogError(f'process {name}: no passing test run summary')
    result['main'] = sum(sums['main'])
    result.update({f'slice_{i}': sum(sums[f'shard-{i}']) for i in range(slices)})
    return result


def select_jobs(tsv, count, daemon_only=False, pool=None):
    rows = [line.split('\t') for line in tsv.splitlines()]
    header, rows = rows[0], rows[1:]
    column = {name: header.index(name) for name in
              ('kind', 'run', 'attempt', 'job', 'step', 'conclusion', 'seconds', 'job_id')
              + (('runner',) if pool else ())}
    jobs, steps = [], {}
    for row in rows:
        value = {name: row[i] for name, i in column.items()}
        if value['job'] != JOB:
            continue
        if value['kind'] == 'job':
            jobs.append(value)
        elif value['kind'] == 'step':
            steps.setdefault(value['job_id'], []).append(value)

    def qualifies(job, conclusions):
        if job['conclusion'] != 'success' or (pool and pool not in job['runner'].split(',')):
            return False
        if daemon_only:
            ran_darwin = 'success' in (conclusions.get(COLLECT_STEP),
                                       conclusions.get(SEQUENTIAL_STEP_PHASES['darwin']))
            return job['attempt'] == '1' and ran_darwin and conclusions.get(APP_STEP) == 'skipped'
        return conclusions.get(APP_STEP) == 'success'

    kind = 'daemon-only' if daemon_only else 'app'
    chosen = []
    for job in jobs:
        own = steps.get(job['job_id'], [])
        if not qualifies(job, {s['step']: s['conclusion'] for s in own}):
            continue
        where = f"run {job['run']} job {job['job_id']}"
        names = [s['step'] for s in own]
        step_phases = {}
        if daemon_only:
            step_phases = OVERLAPPED_STEP_PHASES if COLLECT_STEP in names else SEQUENTIAL_STEP_PHASES
        for name in (PASS_STEP, *step_phases.values()):
            if name not in names:
                raise ValueError(f'{where}: no step {name!r}')
        outside_setup = {START_STEP, *step_phases.values()} if daemon_only else set()
        before = [s for s in own[:names.index(PASS_STEP)]
                  if s['conclusion'] != 'skipped' and s['step'] not in outside_setup]
        if not job['seconds'] or any(not s['seconds'] for s in before):
            raise ValueError(f"{where}: phase 'setup' has an unfinished step")
        phases = {phase: own[names.index(name)]['seconds'] for phase, name in step_phases.items()}
        for phase, seconds in phases.items():
            if not seconds:
                raise ValueError(f'{where}: phase {phase!r} has an unfinished step')
        chosen.append({'run': job['run'], 'job_id': job['job_id'], 'total': float(job['seconds']),
                       'setup': sum(float(s['seconds']) for s in before),
                       **{phase: float(seconds) for phase, seconds in phases.items()}})
        if len(chosen) == count:
            return chosen
    runs = len({row[column['run']] for row in rows if row[column['kind']] == 'job'})
    raise ValueError(f'found {len(chosen)} {kind} convergence jobs in {runs} runs, need {count}')


def app_phases(measured):
    slices = max(sum(1 for key in m if key.startswith('slice_')) for m in measured)
    return ['total', 'setup', 'harness', 'loading', 'build', 'clone', 'tests', 'main'] + \
        [f'slice_{i}' for i in range(slices)]


DAEMON_PHASES = ['total', 'setup', 'daemon build', 'harness', 'loading', 'build', 'tests', 'ephemeral', 'darwin']


def report(measured, names):
    rows = [['run', 'job_id'] + names]
    for m in measured:
        rows.append([m['run'], m['job_id']] + [f'{m[n]:.1f}' if n in m else '' for n in names])
    rows += [[], ['phase', 'median', 'min', 'max', 'samples']]
    for n in names:
        values = [m[n] for m in measured if n in m]
        summary = [f'{f(values):.1f}' for f in (statistics.median, min, max)] if values else [''] * 3
        rows.append([n, *summary, str(len(values))])
    return '\n'.join('\t'.join(row) for row in rows)


def main(argv):
    parser = argparse.ArgumentParser(description='Convergence job phase medians on pull requests.')
    parser.add_argument('--jobs', type=int, default=20)
    parser.add_argument('--scan', type=int, default=200)
    parser.add_argument('--created')
    parser.add_argument('--daemon-only', action='store_true')
    parser.add_argument('--pool', choices=POOLS)
    args = parser.parse_args(argv)
    if args.jobs < 1 or args.scan < 1:
        parser.error('--jobs and --scan must be positive')
    command = ['bash', 'scripts/ci-run-durations.sh', 'pull request', '--all-branches',
               '--limit', str(args.scan)] + (['--created', args.created] if args.created else [])

    def parse(job, lines):
        return parse_daemon_log(lines, overlapped='darwin' not in job) if args.daemon_only else parse_log(lines)

    def measure(job):
        raw = subprocess.check_output(['gh', 'run', 'view', '--repo', REPOSITORY,
                                       '--job', job['job_id'], '--log'], text=True)
        try:
            return dict(job, **parse(job, log_text(raw)))
        except LogError as error:
            raise ValueError(f"run {job['run']} job {job['job_id']}: {error}") from None

    try:
        jobs = select_jobs(subprocess.check_output(command, text=True), args.jobs, args.daemon_only, args.pool)
        with ThreadPoolExecutor(8) as executor:
            measured = list(executor.map(measure, jobs))
    except (ValueError, subprocess.CalledProcessError) as error:
        print(f'convergence-phases: {error}', file=sys.stderr)
        return 1
    print(report(measured, DAEMON_PHASES if args.daemon_only else app_phases(measured)))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
