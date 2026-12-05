#!/usr/bin/env python3
"""Print what the installed `prod` is, without opening or changing it.

An exit run plans around `prod`: the build it runs, whether it serves,
whether it executes, and which credentials its store records. Learning
those only once the owner is at the keyboard costs a turn each (#3757).
This report reads them first, so the go-ahead message can say them.

Usage, from the repository root, after `git fetch origin`:

  python3 -I scripts/read-prod.py

Options exist for the regression suite: --home DIR (default $HOME),
--health-url URL (default http://127.0.0.1:7331, prod's port), --repo DIR
(the checkout git reads, default this one), and --main REF (default
origin/main). The script runs only read-only git, so fetch first.

What it reads, all under the home's `prod` paths as
daemon/cmd/freesided/environment.go (supervisedRoots) and
app/scripts/install-mac-app.sh place them:

- The bundle's Contents/Info.plist, for FreesideBuildCommit and
  FreesideDaemonDigest.
- The unauthenticated GET /health, for `status`, `started_at`, and
  `contract_digest`. Its `version` is unused: the installer doesn't set it.
- Only while `prod` advertises a control socket in
  `<canonical db>.control.json`: the socket's GET /execution report
  (version freeside-execution-v1, daemon/cmd/freesided/control_routes.go),
  its GET /project-images read (version freeside-project-images-v1, the
  bytes `freesided inspect images` prints), and its POST /auth/list command
  route (envelope {"db_path", "payload"} with an argument-array payload,
  daemon/cmd/freesided/store_access.go). All are reads the daemon serves
  from its own open store. scripts/prod-serves-tip.py turns the
  project_images section into a verdict for one repository and tip.

What it never does: open `prod`'s database, take its lock, run
`freesided` (every `freesided -db <prod-db>` verb takes the lock and opens
the store itself when no daemon holds it), or read readiness.json, which
holds the pairing code. It writes nothing.

Output: one JSON object. Each section is an object of facts, or a string
`not read: <reason>` when its source is missing or answered in a shape
this script doesn't recognize; a changed daemon surface shows there rather
than as a wrong fact.

Exit codes:
  0  the report printed, whatever state `prod` is in
  2  usage error
"""

from __future__ import annotations

import argparse
import datetime
import http.client
import json
import os
import plistlib
import socket
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

EXECUTION_REPORT_VERSION = 'freeside-execution-v1'
PROJECT_IMAGES_VERSION = 'freeside-project-images-v1'
TIMEOUT = 5
NO_CONTROL = 'not read: prod advertises no control socket'


def run_git(repo: str, *args: str) -> subprocess.CompletedProcess:
    # An inherited GIT_DIR would point git at another repository.
    env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}
    return subprocess.run(['git', '-C', repo, *args], env=env, stdin=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)


def git(repo: str, *args: str) -> str:
    done = run_git(repo, *args)
    if done.returncode != 0:
        raise RuntimeError(done.stderr.strip() or f'git {args[0]} failed')
    return done.stdout.strip()


def read_installed(bundle: Path) -> dict | str:
    plist = bundle / 'Contents' / 'Info.plist'
    try:
        with plist.open('rb') as f:
            info = plistlib.load(f)
    except FileNotFoundError:
        return f'not read: no bundle Info.plist at {plist}'
    except (OSError, plistlib.InvalidFileException) as error:
        return f'not read: {plist}: {error}'
    commit = info.get('FreesideBuildCommit')
    if not isinstance(commit, str) or not commit:
        return f'not read: {plist} records no FreesideBuildCommit'
    return {
        'bundle': str(bundle),
        'build_commit': commit,
        'dirty': commit.endswith('-dirty'),
        'daemon_digest': info.get('FreesideDaemonDigest'),
    }


def read_main(repo: str, ref: str, installed: dict | str, now: datetime.datetime) -> dict | str:
    try:
        main = git(repo, 'rev-parse', '--verify', '--quiet', ref + '^{commit}')
    except RuntimeError:
        return f'not read: {ref} does not resolve in {repo}'
    report: dict = {'ref': ref, 'commit': main}
    if isinstance(installed, str):
        report['installed'] = 'not read: no installed commit'
        return report
    commit = installed['build_commit'].removesuffix('-dirty')
    try:
        git(repo, 'cat-file', '-e', commit + '^{commit}')
    except RuntimeError:
        report['installed'] = f'not read: installed commit {commit} is not in this checkout'
        return report
    date, timestamp = git(repo, 'log', '-1', '--format=%cI%n%ct', commit).split('\n')
    on_main = run_git(repo, 'merge-base', '--is-ancestor', commit, main).returncode == 0
    report['installed'] = {
        'on_main': on_main,
        'behind': int(git(repo, 'rev-list', '--count', f'{commit}..{main}')),
        'committed_at': date,
        'age_days': round((now.timestamp() - int(timestamp)) / 86400, 1),
    }
    return report


def read_health(base_url: str) -> dict:
    # No proxy: prod listens on this host, and a proxy variable must not
    # send the request anywhere else.
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    url = base_url.rstrip('/') + '/health'
    try:
        with opener.open(url, timeout=TIMEOUT) as response:
            body = json.load(response)
    except urllib.error.HTTPError as error:
        return {'serving': False, 'error': f'GET {url} answered HTTP {error.code}'}
    except (OSError, ValueError) as error:
        return {'serving': False, 'error': f'GET {url}: {error}'}
    if not isinstance(body, dict) or not isinstance(body.get('status'), str) \
            or not isinstance(body.get('started_at'), str):
        return {'serving': False, 'error': f'GET {url}: unrecognized /health answer'}
    return {
        'serving': body['status'] == 'ok',
        'status': body['status'],
        'started_at': body['started_at'],
        'contract_digest': body.get('contract_digest'),
    }


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, path: str) -> None:
        super().__init__('daemon-control', timeout=TIMEOUT)
        self.socket_path = path

    def connect(self) -> None:
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(TIMEOUT)
        sock.connect(self.socket_path)
        self.sock = sock


def control_call(socket_path: str, method: str, route: str, body: object = None) -> object:
    connection = UnixHTTPConnection(socket_path)
    try:
        encoded = None if body is None else json.dumps(body).encode()
        headers = {} if body is None else {'Content-Type': 'application/json'}
        connection.request(method, route, body=encoded, headers=headers)
        response = connection.getresponse()
        payload = response.read(20 << 20)
    finally:
        connection.close()
    decoded = json.loads(payload)
    if response.status != 200:
        message = decoded.get('message') if isinstance(decoded, dict) else None
        raise RuntimeError(f'HTTP {response.status}: {message or "refused"}')
    return decoded


def socket_owner_problem(socket_path: str) -> str | None:
    # The daemon's own client checks the peer's uid; a socket another user
    # put at a stale advertised path must not answer for prod.
    try:
        owner = os.stat(socket_path).st_uid
    except OSError as error:
        return f'{socket_path}: {error.strerror}'
    if owner != os.getuid():
        return f'{socket_path} is owned by uid {owner}, not this user'
    return None


def read_execution(socket_path: str, db: str) -> dict | str:
    route = '/execution?' + urllib.parse.urlencode({'db_path': db})
    try:
        report = control_call(socket_path, 'GET', route)
    except (OSError, ValueError, RuntimeError, http.client.HTTPException) as error:
        return f'not read: GET /execution: {error}'
    if not isinstance(report, dict) or report.get('version') != EXECUTION_REPORT_VERSION:
        version = report.get('version') if isinstance(report, dict) else None
        return f'not read: unrecognized execution report version {json.dumps(version)}'
    execution = report.get('execution')
    if not isinstance(execution, str) or not execution:
        return 'not read: execution report names no execution mode'
    return {
        'environment': report.get('environment'),
        'execution': execution,
        'executes': execution != 'disabled',
    }


def read_project_images(socket_path: str, db: str) -> list | str:
    route = '/project-images?' + urllib.parse.urlencode({'db_path': db})
    try:
        report = control_call(socket_path, 'GET', route)
    except (OSError, ValueError, RuntimeError, http.client.HTTPException) as error:
        return f'not read: GET /project-images: {error}'
    if not isinstance(report, dict) or report.get('version') != PROJECT_IMAGES_VERSION:
        version = report.get('version') if isinstance(report, dict) else None
        return f'not read: unrecognized project images version {json.dumps(version)}'
    projects = report.get('projects')
    if not isinstance(projects, list):
        return 'not read: project images report lists no projects'
    return projects


def read_credentials(socket_path: str, db: str) -> dict | str:
    envelope = {'db_path': db, 'payload': ['-db', db]}
    try:
        result = control_call(socket_path, 'POST', '/auth/list', envelope)
    except (OSError, ValueError, RuntimeError, http.client.HTTPException) as error:
        return f'not read: POST /auth/list: {error}'
    if not isinstance(result, dict) or not isinstance(result.get('output'), str):
        return 'not read: unrecognized /auth/list answer'
    if result.get('error'):
        return f"not read: auth list failed: {result['error']}"
    try:
        listing = json.loads(result['output'])
        identities = [{
            'id': identity['id'],
            'provider': identity['provider'],
            'label': identity['label'],
            'enabled': identity['enabled'],
            'enrollments': [{
                'harness_client': enrollment['harness_client'],
                'auth_method': enrollment['auth_method'],
                'generation': enrollment['generation'],
                'token_expiry': enrollment['token_expiry'],
            } for enrollment in identity['enrollments']],
        } for identity in listing['identities']]
    except (ValueError, KeyError, TypeError) as error:
        return f'not read: unrecognized auth list output ({type(error).__name__}: {error})'
    return {'identities': identities}


def read_control(db: str) -> tuple[dict, str | None]:
    advertisement = Path(db + '.control.json')
    try:
        address = json.loads(advertisement.read_text())
    except FileNotFoundError:
        return {'advertised': False}, None
    except (OSError, ValueError) as error:
        return {'advertised': True, 'error': f'{advertisement}: {error}'}, None
    socket_path = address.get('socket_path') if isinstance(address, dict) else None
    if not isinstance(socket_path, str) or not os.path.isabs(socket_path):
        return {'advertised': True, 'error': f'{advertisement}: no absolute socket_path'}, None
    return {'advertised': True, 'socket_path': socket_path}, socket_path


def main() -> int:
    parser = argparse.ArgumentParser(description="Report the installed prod's state, read-only.")
    parser.add_argument('--home', default=os.environ.get('HOME', ''))
    parser.add_argument('--health-url', default='http://127.0.0.1:7331')
    parser.add_argument('--repo', default=str(Path(__file__).resolve().parent.parent))
    parser.add_argument('--main', default='origin/main')
    args = parser.parse_args()
    if not args.home:
        parser.error('no home: set HOME or pass --home')
    home = Path(args.home)
    bundle = home / 'Applications' / 'Freeside.app'
    # canonicalDatabasePath resolves symlinks the same way, and the daemon
    # names its advertisement and expects db_path by the canonical path.
    db = os.path.realpath(home / 'Library' / 'Application Support' / 'Freeside' / 'daemon' / 'freeside.db')
    now = datetime.datetime.now(datetime.timezone.utc)
    installed = read_installed(bundle)
    report: dict = {
        'read_at': now.isoformat(timespec='seconds'),
        'database': db,
        'installed': installed,
        'main': read_main(args.repo, args.main, installed, now),
        'health': read_health(args.health_url),
    }
    control, socket_path = read_control(db)
    report['control'] = control
    if socket_path is None:
        reason = f"not read: {control['error']}" if control['advertised'] else NO_CONTROL
        report['execution'] = reason
        report['credentials'] = reason
        report['project_images'] = reason
    elif (problem := socket_owner_problem(socket_path)) is not None:
        report['execution'] = report['credentials'] = report['project_images'] = f'not read: {problem}'
    else:
        report['execution'] = read_execution(socket_path, db)
        report['credentials'] = read_credentials(socket_path, db)
        report['project_images'] = read_project_images(socket_path, db)
    json.dump(report, sys.stdout, indent=2)
    sys.stdout.write('\n')
    return 0


if __name__ == '__main__':
    sys.exit(main())
