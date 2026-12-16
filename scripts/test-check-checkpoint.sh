#!/usr/bin/env bash
# check-checkpoint.py against a stand-in home, a stand-in freesided that logs
# every call, and a stand-in repository script that logs if it ever runs;
# reads the real checkpoints.md and install-mac-app.sh, never runs them. No
# network.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
python3 -I -B - "$root" <<'PY'
import importlib.util
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest

root = Path(sys.argv[1])
script = root / 'scripts/check-checkpoint.py'
spec = importlib.util.spec_from_file_location('checkpoint', script)
checkpoint = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checkpoint)

PAIRING = 'QZ7K-PW4M-XR2D'
SENTINEL = 'CHECKPOINT_SUITE_SENTINEL'
FREESIDED = '"$HOME/Applications/Freeside.app/Contents/Resources/freesided"'
PROD_DB = '"$HOME/Library/Application Support/Freeside/daemon/freeside.db"'

# Prints Go flag usage for the verbs the checkpoint lists name, and logs its
# argv, HOME, how many entries HOME held, and its environment's names.
STANDIN_FREESIDED = '''#!/bin/bash
{
  printf 'ARGS:%s\\n' "$*"
  printf 'HOME:%s\\n' "$HOME"
  printf 'HOMEFILES:%s\\n' "$(ls -A "$HOME" | wc -l | tr -d ' ')"
  printf 'ENV:%s\\n' "$(env | cut -d= -f1 | tr '\\n' ' ')"
} >> LOG
usage() {
  echo "Usage of freesided:"
  for f in "$@"; do printf '  -%s string\\n    \\tusage\\n' "$f"; done
  exit 2
}
case "$*" in
  'execution status -h' | 'execution pause -h' | 'execution resume -h') usage db ;;
  'raise-item -h') usage db alert run list ;;
  '-h') usage db listen ;;
  *) echo "unknown subcommand"; exit 2 ;;
esac
'''

STANDIN_SCRIPT = '''#!/usr/bin/env bash
echo ran >> LOG
while [[ $# -gt 0 ]]; do
  case "$1" in
  --force | -f) shift ;;
  --target=*) shift ;;
  prod) shift ;;
  *) exit 2 ;;
  esac
done
'''


def templates():
    text = (root / '.claude/skills/exit-run/references/checkpoints.md').read_text()
    return re.findall(r'```markdown\n(.*?)\n```', text, re.S)


def fill(template):
    named = {
        '<freesided>': FREESIDED, '<prod-db>': PROD_DB, '<db>': PROD_DB,
        '<name>': 'stall', '<run>': 'run-1', '<code>': PAIRING,
        '<api_url>': 'http://127.0.0.1:7400', '<sha>': '0123abc', '<number>': '42',
    }
    for placeholder, value in named.items():
        template = template.replace(placeholder, value)
    while checkpoint.PLACEHOLDER.search(template):
        template = checkpoint.PLACEHOLDER.sub('filled', template)
    return template


class CheckCheckpoint(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="checkpoint's fixtures."))
        self.addCleanup(shutil.rmtree, self.tmp)
        self.home = self.tmp / 'home'
        contents = self.home / 'Applications/Freeside.app/Contents'
        (contents / 'Resources').mkdir(parents=True)
        (contents / 'MacOS').mkdir()
        (contents / 'MacOS/FreesideMac').write_text('')
        db = self.home / 'Library/Application Support/Freeside/daemon/freeside.db'
        db.parent.mkdir(parents=True)
        db.write_text('')
        self.freesided_log = self.tmp / 'freesided.log'
        standin = contents / 'Resources/freesided'
        standin.write_text(STANDIN_FREESIDED.replace('LOG', shlex.quote(str(self.freesided_log))))
        standin.chmod(0o755)
        self.bin = self.tmp / 'bin'
        self.bin.mkdir()
        (self.bin / 'freesided').symlink_to(standin)
        self.repo = self.tmp / 'repo'
        (self.repo / 'scripts').mkdir(parents=True)
        self.script_log = self.tmp / 'script.log'
        repo_script = self.repo / 'scripts/standin.sh'
        repo_script.write_text(STANDIN_SCRIPT.replace('LOG', shlex.quote(str(self.script_log))))
        repo_script.chmod(0o755)

    def check(self, message, repo=None):
        env = dict(os.environ, HOME=str(self.home), PATH=f'{self.bin}:/usr/bin:/bin')
        env[SENTINEL] = 'leak'
        done = subprocess.run(
            [sys.executable, '-I', str(script), '--repo', str(repo or self.repo)],
            input=message, env=env, capture_output=True, text=True)
        return done.returncode, done.stdout + done.stderr

    def freesided_calls(self):
        if not self.freesided_log.exists():
            return []
        lines = self.freesided_log.read_text().splitlines()
        return [dict(line.split(':', 1) for line in lines[i:i + 4]) for i in range(0, len(lines), 4)]

    def test_every_filled_template_passes(self):
        found = templates()
        self.assertGreaterEqual(len(found), 9)
        for template in found:
            with self.subTest(template=template.splitlines()[0]):
                code, out = self.check(fill(template))
                self.assertEqual(code, 0, out)
                self.assertNotIn('refused', out)
        self.assertTrue(self.freesided_calls(), 'no template reached the freesided probe')

    def test_unfilled_template_refuses_each_placeholder(self):
        code, out = self.check(templates()[1])
        self.assertEqual(code, 1)
        self.assertIn('placeholder <freesided>', out)
        self.assertIn('placeholder <prod-db>', out)

    def test_leftover_placeholders(self):
        code, out = self.check(f'Run `{FREESIDED} execution status -db <prod-db>` for #<number>.\n')
        self.assertEqual(code, 1)
        self.assertIn('refused: placeholder <prod-db> is still in the message', out)
        self.assertIn('refused: placeholder <number> is still in the message', out)

    def test_missing_installer_path(self):
        # The #3208 shape: the installer named at a checkout that isn't there.
        message = 'Run `bash "$HOME/src/freeside/app/scripts/install-mac-app.sh" prod --prod`\n'
        code, out = self.check(message)
        self.assertEqual(code, 1)
        self.assertIn(
            "refused: path $HOME/src/freeside/app/scripts/install-mac-app.sh doesn't exist on this host", out)
        code, out = self.check('```sh\nls ~/Applications/Freeside.app ~/missing\n```\n')
        self.assertEqual(code, 1)
        self.assertIn("path ~/missing doesn't exist", out)
        self.assertNotIn('Freeside.app doesn', out)

    def test_unknown_freesided_flag(self):
        code, out = self.check(f'Run `{FREESIDED} execution status -db {PROD_DB} -force`\n')
        self.assertEqual(code, 1)
        self.assertIn("refused: freesided execution status doesn't accept -force", out)
        self.assertNotIn('-db', out)
        code, out = self.check(f'Run `freesided execution -db {PROD_DB}`\n')
        self.assertEqual(code, 1)
        self.assertIn('refused: freesided execution lists no flags for -h', out)

    def test_unknown_script_option(self):
        code, out = self.check('Run `bash scripts/standin.sh prod --force --target=x --bogus`\n')
        self.assertEqual(code, 1)
        self.assertIn("refused: scripts/standin.sh doesn't accept --bogus", out)
        self.assertNotIn('--force', out)
        self.assertNotIn('--target', out)
        code, out = self.check('Run `scripts/missing.sh --force`\n')
        self.assertEqual(code, 1)
        self.assertIn("refused: repository script scripts/missing.sh doesn't exist", out)
        self.assertFalse(self.script_log.exists(), 'a repository script was run')

    def test_skips_are_named_not_silent(self):
        # A fence indented under a list item is still a fence: its lines stay
        # separate commands.
        code, out = self.check(
            f'1. Run:\n\n    ```sh\n    {FREESIDED} execution status -db {PROD_DB}\n'
            f'    bash scripts/standin.sh --force\n    ```\n')
        self.assertEqual(code, 0, out)
        code, out = self.check(f'Run `time {FREESIDED} execution status -bogus`\n')
        self.assertEqual(code, 1)
        self.assertIn("doesn't accept -bogus", out)
        other = self.home / 'other.sh'
        other.write_text('')
        code, out = self.check(f'Run `./freesided -db {PROD_DB}` and `bash {shlex.quote(str(other))} --x`\n')
        self.assertEqual(code, 0, out)
        self.assertIn('unchecked: freesided flags, since ./freesided is not in this directory', out)
        self.assertIn('which is not a script under --repo', out)

    def test_real_installer_options(self):
        message = 'Run `bash app/scripts/install-mac-app.sh prod --prod --launch --yes`\n'
        code, out = self.check(message, repo=root)
        self.assertEqual(code, 1)
        self.assertEqual(out.strip(), "refused: app/scripts/install-mac-app.sh doesn't accept --yes")

    def test_refusals_quote_only_the_token(self):
        message = (f'Pair with `{PAIRING}` and run `ls "/nonexistent/{PAIRING[:4]}x" {PAIRING}`'
                   f' and `{FREESIDED} -db {PROD_DB} -code {PAIRING}` for <device>.\n')
        code, out = self.check(message)
        self.assertEqual(code, 1)
        self.assertIn('/nonexistent/', out)
        self.assertIn("refused: freesided doesn't accept -code", out)
        self.assertNotIn(PAIRING, out)

    def test_probe_runs_only_help_in_an_empty_home(self):
        code, out = self.check(
            f'Run `{FREESIDED} execution status -db {PROD_DB}` and `{FREESIDED} -db {PROD_DB}`'
            f' and `bash scripts/standin.sh --force`\n')
        self.assertEqual(code, 0, out)
        calls = self.freesided_calls()
        self.assertEqual([c['ARGS'] for c in calls], ['execution status -h', '-h'])
        for call in calls:
            self.assertNotEqual(call['HOME'], str(self.home))
            self.assertFalse(call['HOME'].startswith(str(self.home)))
            self.assertEqual(call['HOMEFILES'], '0')
            names = set(call['ENV'].split())
            self.assertNotIn(SENTINEL, names)
            self.assertLessEqual(names, {'PATH', 'HOME', 'TMPDIR', 'PWD', 'SHLVL', '_', 'OLDPWD'})
            self.assertFalse(Path(call['HOME']).exists(), 'the probe home outlived the check')
        self.assertFalse(self.script_log.exists(), 'a repository script was run')


if __name__ == '__main__':
    result = unittest.main(argv=['check-checkpoint'], exit=False, verbosity=1).result
    sys.exit(0 if result.wasSuccessful() else 1)
PY
