#!/usr/bin/env bash
# read-prod.py against a stand-in prod: a home whose database and
# readiness.json are unreadable (mode 000), a temporary git repository for
# the build's distance from main, a loopback /health stub, a Unix-socket
# control stub that logs each request, and a freesided stand-in on PATH that
# logs if it ever runs. Proves the report and that the run writes nothing.
# No network beyond loopback.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
python3 -I -B - "$root" <<'PY'
import hashlib
import http.server
import json
import os
from pathlib import Path
import plistlib
import shutil
import socketserver
import stat
import subprocess
import sys
import tempfile
import threading
import unittest
import urllib.parse

root = Path(sys.argv[1])
script = root / 'scripts/read-prod.py'

HEALTH = {'status': 'ok', 'started_at': '2026-11-20T10:00:00Z', 'contract_digest': 'sha256:abc',
          'version': '', 'features': []}
EXECUTION = {'version': 'freeside-execution-v1', 'environment': 'prod', 'execution': 'claude'}
AUTH_LIST = {'identities': [{
    'id': 'ai_1', 'provider': 'anthropic', 'label': '****wxyz', 'enabled': True,
    'cost_owner': 'owner', 'usage_pool': 'pool_1', 'max_parallel_executions': 1,
    'max_calls_per_site': 0, 'interim': False,
    'enrollments': [{
        'id': 'ce_1', 'harness_client': 'claude_code', 'route': 'subscription',
        'auth_method': 'setup_token', 'credential_mode': 'volume', 'refresh_strategy': 'none',
        'generation': 2, 'token_expiry': '2027-01-01T00:00:00Z',
        'recorded_at': '2026-11-01T00:00:00Z', 'model_catalog': None,
    }],
}]}
PROJECT_IMAGES = {'version': 'freeside-project-images-v1', 'as_of_revision': 7, 'projects': [{
    'project_id': 'freeside', 'repository': 'acme/widgets', 'repository_id': 42,
    'approved_recipe': 'sha256:' + 'a' * 64, 'approved_recipes': ['sha256:' + 'a' * 64],
    'admitted_image': None, 'tip': None, 'latest_refusal': None,
}]}
INSTALLED_DATE = '2026-11-01T00:00:00+00:00'


class Stub(http.server.BaseHTTPRequestHandler):
    def address_string(self):
        return 'stub'

    def log_message(self, *args):
        pass

    def answer(self, method):
        length = int(self.headers.get('Content-Length') or 0)
        body = self.rfile.read(length).decode() if length else None
        self.server.calls.append((method, self.path, json.loads(body) if body else None))
        route = urllib.parse.urlsplit(self.path).path
        answer = self.server.answers.get((method, route))
        encoded = json.dumps(answer if answer is not None else {'message': 'no route'}).encode()
        self.send_response(200 if answer is not None else 404)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)

    def do_GET(self):
        self.answer('GET')

    def do_POST(self):
        self.answer('POST')


class UnixStub(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


def serve(server, answers):
    server.calls, server.answers = [], answers
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return server


def git(repo, *args, date=None):
    env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}
    if date:
        env.update(GIT_AUTHOR_DATE=date, GIT_COMMITTER_DATE=date)
    return subprocess.run(
        ['git', '-C', str(repo), '-c', 'user.name=suite', '-c', 'user.email=suite@example.invalid',
         '-c', 'commit.gpgsign=false', *args],
        env=env, check=True, capture_output=True, text=True).stdout.strip()


def snapshot(tree):
    """Every entry's size, mode, and mtime, and each readable file's sha256."""
    entries = {}
    for directory, names, files in os.walk(tree):
        for name in [*names, *files, '.']:
            path = Path(directory, name)
            info = path.lstat()
            digest = None
            if stat.S_ISREG(info.st_mode) and os.access(path, os.R_OK):
                digest = hashlib.sha256(path.read_bytes()).hexdigest()
            entries[str(path.relative_to(tree))] = (info.st_size, info.st_mode, info.st_mtime_ns, digest)
    return entries


class ReadProd(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='read-prod.'))
        self.addCleanup(shutil.rmtree, self.tmp)
        self.home = self.tmp / 'home'
        self.repo = self.tmp / 'repo'
        self.repo.mkdir()
        git(self.repo, 'init', '-q', '-b', 'main')
        git(self.repo, 'commit', '-q', '--allow-empty', '-m', 'installed', date=INSTALLED_DATE)
        self.installed = git(self.repo, 'rev-parse', 'HEAD')
        for n in range(3):
            git(self.repo, 'commit', '-q', '--allow-empty', '-m', f'later {n}', date='2026-11-20T00:00:00+00:00')
        self.main = git(self.repo, 'rev-parse', 'HEAD')

        contents = self.home / 'Applications/Freeside.app/Contents'
        contents.mkdir(parents=True)
        with (contents / 'Info.plist').open('wb') as f:
            plistlib.dump({'FreesideBuildCommit': self.installed + '-dirty',
                           'FreesideDaemonDigest': 'sha256:daemon'}, f)
        state = self.home / 'Library/Application Support/Freeside'
        (state / 'daemon').mkdir(parents=True)
        self.db = state / 'daemon/freeside.db'
        self.canonical = os.path.realpath(self.db)
        sealed = [self.db, state / 'readiness.json']
        for path in sealed:
            path.write_text('secret')
            path.chmod(0)
        self.addCleanup(lambda: [p.chmod(0o600) for p in sealed])

        # macOS caps a socket path near 104 bytes, so the socket lives in a
        # short directory outside the stand-in home.
        sockets = Path(tempfile.mkdtemp(prefix='rp.', dir='/tmp'))
        self.addCleanup(shutil.rmtree, sockets)
        socket_path = str(sockets / 'c.sock')
        self.control = serve(UnixStub(socket_path, Stub), {
            ('GET', '/execution'): EXECUTION,
            ('GET', '/project-images'): PROJECT_IMAGES,
            ('POST', '/auth/list'): {'output': json.dumps(AUTH_LIST) + '\n'},
        })
        self.addCleanup(self.control.server_close)
        self.addCleanup(self.control.shutdown)
        Path(self.canonical + '.control.json').write_text(json.dumps({'socket_path': socket_path}))
        self.health = serve(http.server.ThreadingHTTPServer(('127.0.0.1', 0), Stub),
                            {('GET', '/health'): HEALTH})
        self.addCleanup(self.health.server_close)
        self.addCleanup(self.health.shutdown)

        self.bin = self.tmp / 'bin'
        self.bin.mkdir()
        self.freesided_log = self.tmp / 'freesided.log'
        standin = self.bin / 'freesided'
        standin.write_text(f'#!/bin/sh\necho "$@" >> {self.freesided_log}\n')
        standin.chmod(0o755)

    def read(self, health_url=None):
        before = snapshot(self.home)
        env = dict(os.environ, PATH=f'{self.bin}:{os.environ["PATH"]}')
        url = health_url or 'http://127.0.0.1:%d' % self.health.server_address[1]
        done = subprocess.run(
            [sys.executable, '-I', str(script), '--home', str(self.home), '--health-url', url,
             '--repo', str(self.repo), '--main', 'main'],
            env=env, capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stderr, '')
        self.assertEqual(snapshot(self.home), before, 'the report changed the stand-in prod tree')
        self.assertFalse(self.freesided_log.exists(), 'the report ran freesided')
        return json.loads(done.stdout)

    def test_serving_report(self):
        report = self.read()
        self.assertEqual(report['database'], self.canonical)
        self.assertEqual(report['installed'], {
            'bundle': str(self.home / 'Applications/Freeside.app'),
            'build_commit': self.installed + '-dirty', 'dirty': True, 'daemon_digest': 'sha256:daemon'})
        main = report['main']
        self.assertEqual(main['commit'], self.main)
        self.assertEqual(main['installed']['behind'], 3)
        self.assertTrue(main['installed']['on_main'])
        self.assertEqual(main['installed']['committed_at'],
                         git(self.repo, 'log', '-1', '--format=%cI', self.installed))
        self.assertGreater(main['installed']['age_days'], 0)
        self.assertEqual(report['health'], {
            'serving': True, 'status': 'ok', 'started_at': '2026-11-20T10:00:00Z',
            'contract_digest': 'sha256:abc'})
        self.assertEqual(report['execution'], {'environment': 'prod', 'execution': 'claude', 'executes': True})
        self.assertEqual(report['credentials'], {'identities': [{
            'id': 'ai_1', 'provider': 'anthropic', 'label': '****wxyz', 'enabled': True,
            'enrollments': [{'harness_client': 'claude_code', 'auth_method': 'setup_token',
                             'generation': 2, 'token_expiry': '2027-01-01T00:00:00Z'}]}]})
        self.assertEqual(report['project_images'], PROJECT_IMAGES['projects'])
        self.assertEqual(self.control.calls, [
            ('GET', '/execution?' + urllib.parse.urlencode({'db_path': self.canonical}), None),
            ('POST', '/auth/list', {'db_path': self.canonical, 'payload': ['-db', self.canonical]}),
            ('GET', '/project-images?' + urllib.parse.urlencode({'db_path': self.canonical}), None),
        ])
        self.assertEqual([c[:2] for c in self.health.calls], [('GET', '/health')])

    def test_not_serving_contacts_no_socket(self):
        Path(self.canonical + '.control.json').unlink()
        self.health.shutdown()
        self.health.server_close()
        report = self.read()
        self.assertFalse(report['health']['serving'])
        self.assertIn('error', report['health'])
        self.assertEqual(report['control'], {'advertised': False})
        self.assertEqual(report['execution'], 'not read: prod advertises no control socket')
        self.assertEqual(report['credentials'], 'not read: prod advertises no control socket')
        self.assertEqual(report['project_images'], 'not read: prod advertises no control socket')
        self.assertEqual(self.control.calls, [])

    def test_unrecognized_execution_version(self):
        self.control.answers[('GET', '/execution')] = dict(EXECUTION, version='freeside-execution-v2')
        report = self.read()
        self.assertEqual(report['execution'],
                         'not read: unrecognized execution report version "freeside-execution-v2"')
        self.assertIn('identities', report['credentials'])

    def test_unrecognized_project_images_version(self):
        self.control.answers[('GET', '/project-images')] = dict(PROJECT_IMAGES, version='freeside-project-images-v2')
        report = self.read()
        self.assertEqual(report['project_images'],
                         'not read: unrecognized project images version "freeside-project-images-v2"')
        self.assertEqual(report['execution']['execution'], 'claude')

    def test_failed_project_images_call(self):
        del self.control.answers[('GET', '/project-images')]
        report = self.read()
        self.assertEqual(report['project_images'], 'not read: GET /project-images: HTTP 404: no route')


if __name__ == '__main__':
    result = unittest.main(argv=['read-prod'], exit=False, verbosity=1).result
    sys.exit(0 if result.wasSuccessful() else 1)
PY
