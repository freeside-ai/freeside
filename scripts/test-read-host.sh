#!/usr/bin/env bash
# read-host.py against stand-ins: a temporary home with or without an
# exit-root machine file and a production rig manifest, a PATH holding only a git wrapper and, per case, a
# `container` or `sysctl` stand-in that logs its arguments, a temporary git
# repository, and a closed loopback port as prod's /health. Proves each
# section, that nothing from the machine file is printed, that the rig
# lease section prints only its allowlisted fields, that the home is
# unchanged, and that the prod section is read-prod.py's report as it prints
# it. No network beyond loopback.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
python3 -I -B - "$root" <<'PY'
import hashlib
import json
import os
from pathlib import Path
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import unittest

root = Path(sys.argv[1])
script = root / 'scripts/read-host.py'
read_prod = root / 'scripts/read-prod.py'

SENTINEL = 'MACHINE-FILE-SENTINEL'
VERSION_OUTPUT = 'container CLI version 1.1.0 (build: release, commit: 5973b9c)'
SECTIONS = ['read_at', 'platform', 'container', 'memory', 'exit_root_machine', 'rig_lease', 'prod']
RIG_SECRET = 'RIG-SECRET-SENTINEL'


def git(repo, *args):
    env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}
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


def closed_port():
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


def write_executable(path, text):
    path.write_text(text)
    path.chmod(0o755)


class ReadHost(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='read-host.'))
        self.addCleanup(shutil.rmtree, self.tmp)
        self.home = self.tmp / 'home'
        self.home.mkdir()
        self.machine = self.home / '.config/freeside/exit-root-machine.json'
        self.rig_manifest = self.home / '.freeside/rig-locks/production-rig.json'
        self.repo = self.tmp / 'repo'
        self.repo.mkdir()
        git(self.repo, 'init', '-q', '-b', 'main')
        git(self.repo, 'commit', '-q', '--allow-empty', '-m', 'main')
        # PATH holds only this directory, so a real container CLI or sysctl
        # on the host can't answer; read-prod.py still needs git.
        self.bin = self.tmp / 'bin'
        self.bin.mkdir()
        write_executable(self.bin / 'git', f'#!/bin/sh\nexec {shutil.which("git")} "$@"\n')
        self.container_log = self.tmp / 'container.log'
        self.sysctl_log = self.tmp / 'sysctl.log'
        self.prod_args = ['--home', str(self.home), '--health-url', f'http://127.0.0.1:{closed_port()}',
                          '--repo', str(self.repo), '--main', 'main']

    def container(self, body):
        write_executable(self.bin / 'container',
                         f'#!/bin/sh\nprintf "%s\\n" "$@" >> {self.container_log}\n{body}\n')

    def sysctl(self, body):
        write_executable(self.bin / 'sysctl',
                         f'#!/bin/sh\nprintf "%s\\n" "$@" >> {self.sysctl_log}\n{body}\n')

    def run_script(self, path, *extra):
        before = snapshot(self.home)
        done = subprocess.run([sys.executable, '-I', str(path), *self.prod_args, *extra],
                              env=dict(os.environ, PATH=str(self.bin)), capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stderr, '')
        self.assertEqual(snapshot(self.home), before, 'the report changed the home tree')
        return done

    def read(self, *extra):
        done = self.run_script(script, *extra)
        report = json.loads(done.stdout)
        self.assertEqual(list(report), SECTIONS)
        return report, done

    def test_container_version_runs_only_version(self):
        self.container(f'echo "{VERSION_OUTPUT}"')
        report, _ = self.read()
        self.assertEqual(report['container'], {'cli': str(self.bin / 'container'), 'version': '1.1.0'})
        self.assertEqual(self.container_log.read_text(), '--version\n')
        self.assertIsInstance(report['platform']['system'], str)

    def test_missing_container_cli(self):
        report, _ = self.read()
        self.assertEqual(report['container'], 'not read: no container CLI on PATH')
        self.assertIsInstance(report['prod'], dict)

    def test_unrecognized_container_output(self):
        for body in ('echo "container version 1.1.0"', 'echo "container CLI version "',
                     r'printf "container \\377 CLI version 1.1.0\\n"', 'exit 3'):
            with self.subTest(body=body):
                self.container(body)
                report, _ = self.read()
                self.assertTrue(report['container'].startswith('not read: '), report['container'])
                self.assertIsInstance(report['exit_root_machine'], dict)
                self.assertIsInstance(report['prod'], dict)

    def test_memory_reads_three_keys_in_one_call(self):
        self.sysctl(r'printf "25769803776\n1\n81\n"')
        report, _ = self.read()
        self.assertEqual(report['memory'],
                         {'physical_bytes': 25769803776, 'pressure_level': 1, 'free_percent': 81})
        self.assertEqual(self.sysctl_log.read_text(),
                         '-n\nhw.memsize\nkern.memorystatus_vm_pressure_level\nkern.memorystatus_level\n')

    def test_missing_sysctl(self):
        report, _ = self.read()
        self.assertEqual(report['memory'], 'not read: no sysctl on PATH')
        self.assertIsInstance(report['prod'], dict)

    def test_unread_memory(self):
        cases = {
            # Linux's sysctl, which knows none of the keys.
            'non-Darwin host': 'echo "sysctl: cannot stat /proc/sys/hw/memsize" >&2; exit 255',
            'failed after a full answer': r'printf "25769803776\n1\n81\n"; exit 1',
            'a key missing': r'printf "25769803776\n1\n"',
            'not a number': r'printf "25769803776\nnormal\n81\n"',
            'a negative number': r'printf "25769803776\n-1\n81\n"',
            'not UTF-8': r'printf "25769803776\n1\n\377\n"',
            'no output': 'exit 0',
        }
        for name, body in cases.items():
            with self.subTest(name):
                self.sysctl(body)
                report, _ = self.read()
                self.assertTrue(report['memory'].startswith('not read: '), report['memory'])
                self.assertIsInstance(report['exit_root_machine'], dict)
                self.assertIsInstance(report['prod'], dict)

    def test_missing_machine_file(self):
        report, _ = self.read()
        self.assertEqual(report['exit_root_machine'], {'path': str(self.machine), 'present': False})

    def test_machine_file_prints_nothing_from_it(self):
        self.machine.parent.mkdir(parents=True)
        self.machine.write_text(json.dumps({'pass': SENTINEL, 'build': SENTINEL}))
        report, done = self.read()
        self.assertEqual(report['exit_root_machine'],
                         {'path': str(self.machine), 'present': True, 'json_object': True})
        self.assertNotIn(SENTINEL, done.stdout + done.stderr)

    def test_machine_file_not_an_object(self):
        other = self.tmp / 'machine.json'
        for text in (f'{SENTINEL} is not JSON', json.dumps([SENTINEL])):
            with self.subTest(text=text):
                other.write_text(text)
                report, done = self.read('--machine', str(other))
                self.assertEqual(report['exit_root_machine'],
                                 {'path': str(other), 'present': True, 'json_object': False})
                self.assertNotIn(SENTINEL, done.stdout + done.stderr)

    def rig_manifest_body(self, **owner):
        """A manifest shaped like daemonlock.RigManifest, with its secrets and
        a field a later version might add set to a sentinel."""
        return {
            'version': 3,
            'owner': {'user': 'operator', 'host': 'mini', 'pid': 4242, **owner},
            'acquired_at': '2026-11-30T09:15:00Z',
            'resources': {
                'state_root': '/roots/fixture/daemon', 'database_path': '/roots/fixture/daemon/freeside.db',
                'listen_address': '100.64.0.9:9100', 'seed_root': '/roots/fixture/seed',
                'lease_root': str(self.rig_manifest.parent), 'containers': [], 'volumes': [], 'networks': [],
            },
            'token_sha256': RIG_SECRET,
            'amendment_ed25519_public_key': RIG_SECRET,
            'future_field': RIG_SECRET,
        }

    def write_rig_manifest(self, body):
        self.rig_manifest.parent.mkdir(parents=True, exist_ok=True)
        self.rig_manifest.write_text(body if isinstance(body, str) else json.dumps(body))

    def test_missing_rig_manifest(self):
        report, _ = self.read()
        self.assertEqual(report['rig_lease'], {'present': False, 'path': str(self.rig_manifest)})

    def test_rig_manifest_prints_only_allowlisted_fields(self):
        self.write_rig_manifest(self.rig_manifest_body(note='exit run'))
        report, done = self.read()
        self.assertEqual(report['rig_lease'], {
            'present': True, 'path': str(self.rig_manifest), 'state_root': '/roots/fixture/daemon',
            'owner': {'user': 'operator', 'host': 'mini', 'pid': 4242, 'note': 'exit run'},
            'acquired_at': '2026-11-30T09:15:00Z',
        })
        self.assertNotIn(RIG_SECRET, done.stdout + done.stderr)

    def test_rig_manifest_without_note(self):
        self.write_rig_manifest(self.rig_manifest_body())
        report, _ = self.read()
        self.assertIsNone(report['rig_lease']['owner']['note'])

    def test_unread_rig_manifest(self):
        no_state_root = self.rig_manifest_body()
        del no_state_root['resources']['state_root']
        string_pid = self.rig_manifest_body(pid='4242')
        cases = {
            'not JSON': f'{RIG_SECRET} is not JSON',
            'a JSON array': json.dumps([RIG_SECRET]),
            'no state root': json.dumps(no_state_root),
            'a string pid': json.dumps(string_pid),
            'not UTF-8': b'\xff',
        }
        for name, body in cases.items():
            with self.subTest(name):
                self.rig_manifest.parent.mkdir(parents=True, exist_ok=True)
                if isinstance(body, bytes):
                    self.rig_manifest.write_bytes(body)
                else:
                    self.write_rig_manifest(body)
                report, done = self.read()
                self.assertTrue(report['rig_lease'].startswith(f'not read: {self.rig_manifest}: '),
                                report['rig_lease'])
                self.assertNotIn(RIG_SECRET, done.stdout + done.stderr)
                self.assertIsInstance(report['exit_root_machine'], dict)
                self.assertIsInstance(report['prod'], dict)

    def test_dangling_rig_manifest_symlink_is_not_read(self):
        self.rig_manifest.parent.mkdir(parents=True)
        self.rig_manifest.symlink_to(self.tmp / 'gone.json')
        report, _ = self.read()
        self.assertTrue(report['rig_lease'].startswith(f'not read: {self.rig_manifest}: '), report['rig_lease'])
        self.assertIsInstance(report['prod'], dict)

    def test_prod_is_read_prod_report(self):
        report, _ = self.read()
        direct = json.loads(self.run_script(read_prod).stdout)
        # The two runs read the clock separately.
        report['prod'].pop('read_at')
        direct.pop('read_at')
        self.assertEqual(report['prod'], direct)

    def test_read_prod_failure_is_not_read(self):
        # A copy of read-host.py beside a read-prod.py stand-in, since the
        # script runs the read-prod.py in its own directory.
        scripts = self.tmp / 'scripts'
        scripts.mkdir()
        shutil.copy(script, scripts / 'read-host.py')
        self.container(f'echo "{VERSION_OUTPUT}"')
        cases = {
            'import sys; sys.exit(1)': 'not read: read-prod.py exited 1',
            'print("{} {}")': 'not read: read-prod.py printed something other than JSON',
            'print("[]")': 'not read: read-prod.py printed something other than one JSON object',
            r'import sys; sys.stdout.buffer.write(b"\xff")': 'not read: read-prod.py printed something other than JSON',
            'import sys; sys.stderr.write("x"); print("{}")': 'not read: read-prod.py wrote to stderr',
        }
        for body, want in cases.items():
            with self.subTest(body=body):
                (scripts / 'read-prod.py').write_text(body + '\n')
                done = self.run_script(scripts / 'read-host.py')
                report = json.loads(done.stdout)
                self.assertEqual(report['prod'], want)
                self.assertEqual(report['container']['version'], '1.1.0')

    def test_usage_error_exits_2(self):
        done = subprocess.run([sys.executable, '-I', str(script), '--no-such-option'],
                              capture_output=True, text=True)
        self.assertEqual(done.returncode, 2)
        self.assertEqual(done.stdout, '')


if __name__ == '__main__':
    result = unittest.main(argv=['read-host'], exit=False, verbosity=1).result
    sys.exit(0 if result.wasSuccessful() else 1)
PY
