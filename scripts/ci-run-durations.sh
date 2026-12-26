#!/usr/bin/env bash
# Print job and step seconds, then successful-job medians, for recent CI runs.
# Usage: ci-run-durations.sh <workflow-name> [--branch main | --all-branches]
#          [--created RANGE] [--limit N]
# --all-branches reads every branch's runs, as pull request runs sit on their
# head branches; --created passes a gh run list date range (2026-11-11..2026-11-16).
# The runner column is the job's runner labels, joined by commas. The last
# column is the job ID, for gh run view --job ID --log.
# Cohorts: ci-run-durations.sh --cohort samples.json --out DIRECTORY
#   measures recorded run/attempt pairs, keeps the raw API responses, and
#   reports each class of run. daemon/README.md (CI Shards And Coverage
#   Evidence) defines the manifest, the classes, and the measures.
# Requires authenticated gh and jq. Run from the repository to measure.
# Re-runs report the latest attempt; save each report before the next re-run.
set -euo pipefail

if [[ ${1:-} == --cohort ]]; then
  [[ $# == 4 && $3 == --out ]] || { echo 'usage: ci-run-durations.sh --cohort samples.json --out DIRECTORY' >&2; exit 2; }
  python3 - "$2" "$4" <<'PY'
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
import json
from pathlib import Path
import re
import statistics
import subprocess
import sys

COHORTS = ('baseline', 'candidate')
MACOS_POOLS = ('fleet-mini', 'xcode-27')
WAIT_ONLY_JOB = 'macos-main queue wait'
SHARD = re.compile(r'(.*[ (])(\d+)/(\d+)\)$')
MEDIANS = ('wall_seconds', 'path_execution_seconds', 'path_queue_seconds', 'longest_job_seconds')
COLUMNS = ('runs', 'clean', 'acquisition_losses', *MEDIANS, 'fleet_mini_seconds')

manifest, destination = Path(sys.argv[1]), Path(sys.argv[2])
destination.mkdir(parents=True, exist_ok=True)

def require(ok, message):
    if not ok:
        raise ValueError(message)

def stamp(value):
    require(isinstance(value, str) and value.endswith('Z'), 'missing UTC timestamp')
    return datetime.fromisoformat(value.replace('Z', '+00:00')).timestamp()

def api(path, name, pages=False):
    command = ['gh', 'api', 'repos/freeside-ai/freeside/' + path]
    if pages:
        command += ['--paginate', '--slurp']
    raw = subprocess.check_output(command, text=True)
    (destination / name).write_text(raw)
    return json.loads(raw)

def duration(job):
    require(job.get('conclusion'), 'unfinished job or step')
    seconds = stamp(job.get('completed_at')) - stamp(job.get('started_at'))
    require(seconds >= 0, 'reversed job or step timestamps')
    return seconds

def assigned(job):
    return bool(job.get('runner_name'))

def macos_pools(ran):
    return [pool for pool in MACOS_POOLS if any(pool in j['labels'] for j in ran)]

def classify(run, ran):
    if run['event'] == 'push':
        return 'main:' + Path(run['path']).stem
    require(run['event'] == 'pull_request', 'unsupported event')
    pool = '+'.join(macos_pools(ran))
    components = [c for c in ('app', 'daemon') if any(j['name'].startswith(c + ' / ') for j in ran)]
    if components:
        return f"{pool or 'no-macos'}:{'+'.join(components)}"
    if pool:
        return pool + ':scripts'
    return 'scripts-only' if any(j['name'].startswith('scripts / ') for j in ran) else 'docs-or-tiny'

def copied_from_earlier_attempt(job):
    return job['run_attempt'] > 1 and stamp(job['started_at']) < stamp(job['created_at'])

def fleet_mini_seconds(ran):
    try:
        return sum(duration(j) for j in ran
                   if 'fleet-mini' in j['labels'] and assigned(j) and not copied_from_earlier_attempt(j))
    except ValueError:
        return None

def lost_acquisition(sample, run, ran):
    return (sample['attempt'] == 1 and run['event'] == 'pull_request' and run['conclusion'] == 'failure'
            and any(j['conclusion'] == 'cancelled' and not assigned(j) for j in ran))

def require_whole_shard_families(ran):
    families = defaultdict(set)
    for job in ran:
        match = SHARD.match(job['name'])
        if match:
            families[match[1]].add((int(match[2]), int(match[3])))
    for family, shards in families.items():
        count = max(total for _, total in shards)
        require(shards == {(index, count) for index in range(1, count + 1)}, f'gap in sharded jobs: {family}')

def time_job(job):
    seconds = duration(job)
    queue = stamp(job['started_at']) - stamp(job.get('created_at'))
    require(queue >= 0, 'job starts before it was created')
    steps = [{'step': s['name'], 'conclusion': s['conclusion'], 'seconds': duration(s)}
             for s in job['steps'] if s['conclusion'] != 'skipped']
    waits_only = job['name'] == WAIT_ONLY_JOB
    return {'job': job['name'], 'runner': ','.join(job['labels']),
            'created': stamp(job['created_at']), 'completed': stamp(job['completed_at']),
            'execution_seconds': 0 if waits_only else seconds,
            'queue_seconds': queue + seconds if waits_only else queue, 'steps': steps}

def critical_path(trigger, timed, last):
    path, remaining = [last], [t for t in timed if t is not last]
    while True:
        earlier = [t for t in remaining if t['completed'] <= path[0]['created']]
        if not earlier:
            break
        previous = max(earlier, key=lambda t: t['completed'])
        remaining.remove(previous)
        path.insert(0, previous)
    ends = [trigger] + [t['completed'] for t in path[:-1]]
    return [{'job': t['job'], 'execution_seconds': t['execution_seconds'], 'queue_seconds': t['queue_seconds'],
             'handoff_seconds': t['created'] - end} for t, end in zip(path, ends)]

def measure(sample, run, pages, original):
    result = {'cohort': sample['cohort'], 'run': sample['run'], 'attempt': sample['attempt'],
              'class': 'unclassified', 'head': run.get('head_sha'),
              'bases': [p['base']['sha'] for p in run.get('pull_requests', [])],
              'event': run.get('event'), 'status': run.get('status'),
              'conclusion': run.get('conclusion'), 'complete': False,
              'excluded_reason': sample.get('excluded_reason'),
              'acquisition_loss': False, 'fleet_mini_seconds': None}
    try:
        jobs = [j for page in pages for j in page['jobs']]
        require(run['id'] == sample['run'] and run['run_attempt'] == sample['attempt'],
                'run/attempt identity mismatch')
        require(original['id'] == sample['run'], 'original run identity mismatch')
        require(all(j['run_attempt'] == sample['attempt'] and j['run_id'] == sample['run'] for j in jobs),
                'job belongs to another run or attempt')
        ran = [j for j in jobs if j['conclusion'] != 'skipped']
        result['class'] = classify(run, ran)
        require(jobs and all(page['total_count'] == len(jobs) for page in pages), 'job list is incomplete')
        repeated = [name for name, count in Counter(j['name'] for j in jobs).items() if count > 1]
        require(not repeated, f'job name repeats: {repeated}')
        result['fleet_mini_seconds'] = fleet_mini_seconds(ran)
        result['acquisition_loss'] = lost_acquisition(sample, run, ran)

        trigger = run['created_at'] if sample['attempt'] == 1 else sample.get('triggered_at')
        if sample['attempt'] > 1:
            require(sample.get('trigger_source'), 'rerun requires a verified trigger source')
        trigger = stamp(trigger)
        require(trigger >= stamp(original['created_at']), 'trigger precedes run creation')
        result['triggered_at'] = datetime.fromtimestamp(trigger, timezone.utc).isoformat()
        result['trigger_source'] = 'run.created_at' if sample['attempt'] == 1 else sample['trigger_source']
        require(run['status'] == 'completed' and run['conclusion'] == 'success',
                f"run is {run['status']}/{run['conclusion']}")

        if run['event'] == 'push':
            require(run['head_branch'] == 'main', 'push run is not on main')
        else:
            names = [j['name'] for j in ran]
            require('select components' in names and 'required' in names, 'missing PR selection or required gate')
            require(len(macos_pools(ran)) < 2, 'jobs ran on both macOS pools')
            require(not result['class'].startswith('no-macos'), 'no macOS job ran')
        require_whole_shard_families(ran)
        timed = [time_job(j) for j in ran]
        for job in ran:
            require(job['conclusion'] == 'success', f"job did not succeed: {job['name']}")
        require(min(t['created'] for t in timed) >= trigger, 'job created before trigger')
        end = max(t['completed'] for t in timed)
        final = [t for t in timed if t['completed'] == end and (run['event'] == 'push' or t['job'] == 'required')]
        require(final, 'required finished before another job')

        path = critical_path(trigger, timed, final[0])
        longest = max(timed, key=lambda t: t['execution_seconds'])
        totals = {kind: sum(p[f'{kind}_seconds'] for p in path) for kind in ('execution', 'queue', 'handoff')}
        require(sum(totals.values()) == end - trigger, 'critical path does not add up to wall time')
        result.update({f'path_{kind}_seconds': seconds for kind, seconds in totals.items()},
                      wall_seconds=end - trigger, critical_path=path, longest_job=longest['job'],
                      longest_job_seconds=longest['execution_seconds'],
                      jobs=[{k: v for k, v in t.items() if k not in ('created', 'completed')} for t in timed],
                      complete=not result['excluded_reason'])
    except (KeyError, TypeError, ValueError) as error:
        result['error'] = str(error)
    return result

def fetch_and_measure(sample):
    run_id, attempt = sample['run'], sample['attempt']
    prefix = f'{run_id}-{attempt}'
    run = api(f'actions/runs/{run_id}/attempts/{attempt}', prefix + '-run.json')
    original = api(f'actions/runs/{run_id}', prefix + '-original-run.json') if attempt > 1 else run
    pages = api(f'actions/runs/{run_id}/attempts/{attempt}/jobs?per_page=100', prefix + '-jobs.json', pages=True)
    return measure(sample, run, pages, original)

def total_fleet_mini(reports):
    values = [r['fleet_mini_seconds'] for r in reports]
    return None if None in values else sum(values)

def summarize(name, reports):
    clean = [r for r in reports if r['complete']]
    return {'runs': len(reports), 'clean': len(clean),
            'acquisition_losses': None if name.startswith('main:') else sum(r['acquisition_loss'] for r in reports),
            **{key: statistics.median(r[key] for r in clean) if clean else None for key in MEDIANS},
            'fleet_mini_seconds': total_fleet_mini(reports)}

def row(cohort, name, summary):
    values = [summary.get(column) for column in COLUMNS]
    return '\t'.join([cohort, name] + ['' if v is None else f'{v:.10g}' for v in values])

try:
    samples = json.loads(manifest.read_text())
    require(isinstance(samples, list) and samples, 'cohort must be a nonempty array')
    identities, attempts = set(), {}
    for sample in samples:
        require(sample.get('cohort') in COHORTS, 'unknown cohort')
        run_id, attempt = sample['run'], sample['attempt']
        require(type(run_id) is int and run_id > 0 and type(attempt) is int and attempt > 0,
                'invalid run/attempt identity')
        require((run_id, attempt) not in identities, 'duplicate run/attempt')
        identities.add((run_id, attempt))
        require(attempts.setdefault(sample['cohort'], attempt) == attempt,
                f"{sample['cohort']} cohort mixes attempt numbers")
    with ThreadPoolExecutor(8) as pool:
        reports = list(pool.map(fetch_and_measure, samples))
    classes, totals = {}, {}
    print('\t'.join(('cohort', 'class') + COLUMNS))
    for cohort in (c for c in COHORTS if c in attempts):
        members = [r for r in reports if r['cohort'] == cohort]
        groups = defaultdict(list)
        for r in members:
            groups[r['class']].append(r)
        classes[cohort] = {name: summarize(name, groups[name]) for name in sorted(groups)}
        totals[cohort] = total_fleet_mini(members)
        for name, summary in classes[cohort].items():
            print(row(cohort, name, summary))
        print(row(cohort, 'all', {'runs': len(members), 'clean': sum(r['complete'] for r in members),
                                  'fleet_mini_seconds': totals[cohort]}))
    output = {'samples': reports, 'classes': classes, 'fleet_mini_seconds': totals}
    (destination / 'report.json').write_text(json.dumps(output, indent=2) + '\n')
except (OSError, ValueError, KeyError, TypeError, subprocess.CalledProcessError) as error:
    print(f'ci-run-durations: {error}', file=sys.stderr)
    sys.exit(1)
PY
  exit $?
fi

usage() {
  echo "usage: $0 <workflow-name> [--branch main | --all-branches] [--created RANGE] [--limit N]" >&2
  exit 2
}

[[ $# -gt 0 ]] || usage
workflow=$1
shift
branch=main
branch_given=""
all_branches=""
created=""
limit=6
while [[ $# -gt 0 ]]; do
  case $1 in
    --branch) [[ $# -ge 2 && -n $2 ]] || usage; branch=$2; branch_given=1; shift 2 ;;
    --all-branches) all_branches=1; shift ;;
    --created) [[ $# -ge 2 && -n $2 ]] || usage; created=$2; shift 2 ;;
    --limit) [[ $# -ge 2 ]] || usage; limit=$2; shift 2 ;;
    *) usage ;;
  esac
done
[[ $limit =~ ^[1-9][0-9]*$ ]] || usage
[[ -z $all_branches || -z $branch_given ]] || usage
filters=(--branch "$branch")
[[ -z $all_branches ]] || filters=()
[[ -z $created ]] || filters+=(--created "$created")

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
gh run list --workflow "$workflow" ${filters[@]+"${filters[@]}"} --limit "$limit" \
  --json databaseId,headSha,createdAt >"$scratch/runs.json"
jq -r '.[].databaseId' "$scratch/runs.json" >"$scratch/ids"
fetch_jobs() {
  gh api --paginate "repos/{owner}/{repo}/actions/runs/$2/jobs?per_page=100" | jq -c '.jobs[]' >"$1/$2.jsonl"
}
export -f fetch_jobs
[[ ! -s $scratch/ids ]] ||
  xargs -n 1 -P 8 bash -euo pipefail -c 'fetch_jobs "$@"' fetch_jobs "$scratch" <"$scratch/ids"
touch "$scratch/jobs.jsonl"
while IFS= read -r run_id; do
  cat "$scratch/$run_id.jsonl" >>"$scratch/jobs.jsonl"
done <"$scratch/ids"

jq -rs --slurpfile runs "$scratch/runs.json" '
  def seconds:
    if .started_at != null and .completed_at != null and .status == "completed"
    then (.completed_at | fromdateiso8601) - (.started_at | fromdateiso8601)
    else null end;
  def median:
    sort | length as $n |
    if $n % 2 == 1 then .[$n / 2 | floor]
    else (.[($n / 2) - 1] + .[$n / 2]) / 2 end;
  . as $jobs |
  (["kind", "run", "attempt", "sha", "job", "step", "conclusion", "seconds", "samples", "runner", "job_id"] | @tsv),
  ($jobs[] | . as $job |
    ($runs[0][] | select(.databaseId == $job.run_id) | .headSha) as $sha |
    (.labels | join(",")) as $runner |
    (["job", .run_id, .run_attempt, $sha, .name, "", .conclusion, seconds, "", $runner, .id] | @tsv),
    (.steps[] | ["step", $job.run_id, $job.run_attempt, $sha, $job.name,
      .name, .conclusion, seconds, "", $runner, $job.id] | @tsv)),
  ($jobs | map(select(.conclusion == "success" and seconds != null)) |
    group_by(.name)[] |
    ["median", "", "", "", .[0].name, "", "success",
      (map(seconds) | median), length, "", ""] | @tsv)
' "$scratch/jobs.jsonl"
