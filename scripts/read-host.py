#!/usr/bin/env python3
"""Print what this host can verify, without changing it.

A unit whose acceptance needs a real host (the Apple `container` CLI, an
installed `prod`, the exit-root machine file) can only be verified on a
host that has them. Learning that per unit, late, sent work through on
stand-ins (#3783). This report reads the facts first, so a plan can name
them and an implementer can check them before claiming
(docs/coordination.md, Stages and Session Start).

Usage, from the repository root, after `git fetch origin`:

  python3 -I scripts/read-host.py

Options: --home DIR (default $HOME), --machine FILE (default
<home>/.config/freeside/exit-root-machine.json, the file
scripts/exit-root.sh reads), and --health-url, --repo, and --main, passed
to scripts/read-prod.py unchanged (its docstring has their defaults).

What it reads:

- The OS and CPU, from Python's `platform` module.
- The Apple `container` CLI on PATH: it runs `container --version` and
  nothing else, and parses the output the way ParseRuntimeVersion in
  daemon/internal/ward/runtime_cli.go does.
- The host's memory: its physical size, its pressure level (the key the
  daemon's own pressure hold reads, daemon/internal/cordon/
  memory_pressure_darwin.go; 1 is normal), and the free-memory percentage
  `memory_pressure -Q` reports, all from one `sysctl -n` call. The rule
  that compares them with what a rehearsal needs is the exit-run skill's
  (Prepare Without The Owner), not this script's.
- Whether the exit-root machine file exists and parses as a JSON object.
  It prints no value from the file.
- The production rig lease manifest,
  <home>/.freeside/rig-locks/production-rig.json (rigGlobalStateName under
  the lease root in daemon/internal/daemonlock/rig.go), read as a plain file
  with no lock. It prints only the holder's state root, owner (user, host,
  pid, and note), and acquired_at, picked field by field, so the token
  digest, the amendment key, and any field a later manifest adds never
  print. A manifest that exists, live or stale, is a lease the exit run
  must account for; its presence alone can't tell a live holder from a
  stale one (`freesided rig recover` decides that).
- The whole scripts/read-prod.py report, from running that script with the
  same --home, --health-url, --repo, and --main. That script stays the one
  place that knows prod's surfaces; its credential section names identities
  by id, provider, and label, never a token.

What it never does: install anything, run `freesided` or any command that
changes `prod`, or read the host's own logins (`gh`, Claude, Codex). It
writes nothing.

Output: one JSON object with `read_at`, `platform`, `container`,
`memory`, `exit_root_machine`, `rig_lease`, and `prod`. Each section is an object of
facts, or a string `not read: <reason>` when its source is missing or
answered in a shape this script doesn't recognize; one section failing
never hides the others.

Exit codes:
  0  the report printed, whatever state the host is in
  2  usage error
"""

from __future__ import annotations

import argparse
import datetime
import json
import os
import platform
import shutil
import subprocess
import sys
from pathlib import Path

CONTAINER_VERSION_PREFIX = 'container CLI version '
CONTAINER_TIMEOUT = 10
MEMORY_KEYS = {
    'physical_bytes': 'hw.memsize',
    'pressure_level': 'kern.memorystatus_vm_pressure_level',
    'free_percent': 'kern.memorystatus_level',
}
SYSCTL_TIMEOUT = 10
# read-prod.py makes up to three network calls of 5 seconds each, plus git.
READ_PROD_TIMEOUT = 60


def read_platform() -> dict:
    report = {'system': platform.system(), 'machine': platform.machine()}
    if mac := platform.mac_ver()[0]:
        report['macos'] = mac
    return report


def parse_container_version(out: str) -> str | None:
    # Mirrors ParseRuntimeVersion: the whole trimmed output must start with
    # the prefix, and the version is the next word, with no whitespace in it.
    rest = out.strip()
    if not rest.startswith(CONTAINER_VERSION_PREFIX):
        return None
    version = rest[len(CONTAINER_VERSION_PREFIX):].split(' ', 1)[0]
    if not version or any(c.isspace() for c in version):
        return None
    return version


def read_container() -> dict | str:
    cli = shutil.which('container')
    if cli is None:
        return 'not read: no container CLI on PATH'
    try:
        done = subprocess.run([cli, '--version'], stdin=subprocess.DEVNULL, capture_output=True,
                              timeout=CONTAINER_TIMEOUT)
    except subprocess.TimeoutExpired:
        return f'not read: {cli} --version took over {CONTAINER_TIMEOUT}s'
    except OSError as error:
        return f'not read: {cli} --version: {error.strerror}'
    if done.returncode != 0:
        return f'not read: {cli} --version exited {done.returncode}'
    # Decoded here, not by subprocess, so bytes that aren't UTF-8 read as
    # unrecognized output instead of raising and losing the whole report.
    out = done.stdout.decode(errors='replace')
    version = parse_container_version(out)
    if version is None:
        return f'not read: {cli} --version printed unrecognized output {json.dumps(out.strip()[:120])}'
    return {'cli': cli, 'version': version}


def read_memory() -> dict | str:
    # The keys are macOS's, so another system's sysctl fails on them and
    # needs no check of its own here.
    cli = shutil.which('sysctl')
    if cli is None:
        return 'not read: no sysctl on PATH'
    try:
        done = subprocess.run([cli, '-n', *MEMORY_KEYS.values()], stdin=subprocess.DEVNULL,
                              capture_output=True, timeout=SYSCTL_TIMEOUT)
    except subprocess.TimeoutExpired:
        return f'not read: {cli} took over {SYSCTL_TIMEOUT}s'
    except OSError as error:
        return f'not read: {cli}: {error.strerror}'
    if done.returncode != 0:
        return f'not read: {cli} exited {done.returncode}'
    lines = done.stdout.decode(errors='replace').splitlines()
    if len(lines) != len(MEMORY_KEYS) or not all(line.isascii() and line.isdigit() for line in lines):
        return f'not read: {cli} printed something other than {len(MEMORY_KEYS)} numbers'
    return dict(zip(MEMORY_KEYS, map(int, lines)))


def read_machine(path: Path) -> dict | str:
    try:
        text = path.read_text()
    except FileNotFoundError:
        return {'path': str(path), 'present': False}
    except (OSError, UnicodeDecodeError) as error:
        return f'not read: {path}: {getattr(error, "strerror", None) or type(error).__name__}'
    # Parse only to say whether it is an object; nothing from it is printed.
    try:
        is_object = isinstance(json.loads(text), dict)
    except ValueError:
        is_object = False
    return {'path': str(path), 'present': True, 'json_object': is_object}


def read_rig_lease(home: Path) -> dict | str:
    path = home / '.freeside' / 'rig-locks' / 'production-rig.json'
    # Absent only when lstat finds nothing, as daemonlock.RigManifestPresent
    # decides, so a dangling symlink or an unreadable file is not read.
    try:
        path.lstat()
    except FileNotFoundError:
        return {'present': False, 'path': str(path)}
    except OSError as error:
        return f'not read: {path}: {error.strerror or type(error).__name__}'
    try:
        manifest = json.loads(path.read_text(encoding='utf-8'))
    except OSError as error:
        return f'not read: {path}: {error.strerror or type(error).__name__}'
    except UnicodeDecodeError:
        return f'not read: {path}: not UTF-8'
    except ValueError:
        return f'not read: {path}: not JSON'
    if not isinstance(manifest, dict):
        return f'not read: {path}: not a JSON object'
    owner = manifest.get('owner')
    resources = manifest.get('resources')
    if not isinstance(owner, dict) or not isinstance(resources, dict):
        return f'not read: {path}: no owner or resources object'
    note = owner.get('note')
    pid = owner.get('pid')
    fields = (resources.get('state_root'), owner.get('user'), owner.get('host'), manifest.get('acquired_at'))
    if (not all(isinstance(field, str) for field in fields) or type(pid) is not int
            or not (note is None or isinstance(note, str))):
        return f'not read: {path}: a field is missing or of the wrong type'
    state_root, user, host, acquired_at = fields
    # Built from an allowlist, never by deleting keys from the manifest.
    return {
        'present': True,
        'path': str(path),
        'state_root': state_root,
        'owner': {'user': user, 'host': host, 'pid': pid, 'note': note},
        'acquired_at': acquired_at,
    }


def read_prod(args: argparse.Namespace) -> dict | str:
    script = Path(__file__).resolve().parent / 'read-prod.py'
    command = [sys.executable, '-I', str(script), '--home', args.home]
    for flag, value in (('--health-url', args.health_url), ('--repo', args.repo), ('--main', args.main)):
        if value is not None:
            command += [flag, value]
    try:
        done = subprocess.run(command, stdin=subprocess.DEVNULL, capture_output=True,
                              timeout=READ_PROD_TIMEOUT)
    except subprocess.TimeoutExpired:
        return f'not read: read-prod.py took over {READ_PROD_TIMEOUT}s'
    except OSError as error:
        return f'not read: read-prod.py: {error.strerror}'
    if done.returncode != 0:
        return f'not read: read-prod.py exited {done.returncode}'
    if done.stderr:
        return 'not read: read-prod.py wrote to stderr'
    try:
        report = json.loads(done.stdout)
    except ValueError:
        return 'not read: read-prod.py printed something other than JSON'
    if not isinstance(report, dict):
        return 'not read: read-prod.py printed something other than one JSON object'
    return report


def main() -> int:
    parser = argparse.ArgumentParser(description='Report what this host can verify, read-only.')
    parser.add_argument('--home', default=os.environ.get('HOME', ''))
    parser.add_argument('--machine')
    # Passed through only when given, so read-prod.py keeps its own defaults.
    parser.add_argument('--health-url')
    parser.add_argument('--repo')
    parser.add_argument('--main')
    args = parser.parse_args()
    if not args.home:
        parser.error('no home: set HOME or pass --home')
    machine = Path(args.machine or Path(args.home) / '.config' / 'freeside' / 'exit-root-machine.json')
    now = datetime.datetime.now(datetime.timezone.utc)
    report = {
        'read_at': now.isoformat(timespec='seconds'),
        'platform': read_platform(),
        'container': read_container(),
        'memory': read_memory(),
        'exit_root_machine': read_machine(machine),
        'rig_lease': read_rig_lease(Path(args.home)),
        'prod': read_prod(args),
    }
    json.dump(report, sys.stdout, indent=2)
    sys.stdout.write('\n')
    return 0


if __name__ == '__main__':
    sys.exit(main())
