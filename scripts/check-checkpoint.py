#!/usr/bin/env python3
"""Refuse an operator checkpoint message that would fail at the keyboard.

An exit run hands the operator checkpoint lists to run by hand
(.claude/skills/exit-run/references/checkpoints.md). A list sent with a
placeholder still in it, a wrong path, or a flag its program doesn't take
costs the owner a turn to correct (#3757). This check reads the filled
message and refuses it when it has any of those, before it is sent.

Usage, from the repository root:

  python3 -I scripts/check-checkpoint.py [--repo DIR] < message.md

It reads stdin, so a list holding a pairing code never has to be written
to a file. --repo names the checkout whose shell scripts it reads; it
defaults to the checkout holding this file.

What it refuses, one line per problem:

- A bracketed placeholder anywhere in the message: a `<...>` that starts
  with a letter or a backtick and holds no `<`, `>`, or line break, such
  as `<prod-db>` or the `<number>` of `#<number>`. An HTML comment and an
  `<http...>` autolink are not placeholders.
- In an inline code span or a fenced block line, an absolute, `~/`,
  `$HOME/`, or `${HOME}/` path that doesn't exist on this host, including
  the value of a `--flag=/path` token. A path a command would create counts
  as missing, so a checkpoint names only paths that exist.
- A flag that a named `freesided` verb doesn't accept. The verb is the run
  of lowercase words after the binary; the check runs exactly
  `<binary> <verb words> -h` and reads the flags Go's usage lists.
- An option that a repository shell script (under scripts/ or
  app/scripts/) doesn't accept, read from the script's `case` arms, and a
  repository script that doesn't exist.

What it never does: run a shell script, pass the message's own arguments
to any program, or echo more of the message than the offending token. The
`freesided` probe runs with an empty, temporary HOME and TMPDIR, PATH
/usr/bin:/bin, no other environment, stdin closed, and a 10-second limit,
so it can't reach any daemon root. Lines starting `unchecked:` name what
it could not check (a span shlex can't split, a path holding another
variable or a glob, a script with no option arms or outside --repo, a
`freesided` it can't find); they don't fail the check. A bare `freesided`
is checked against the one on this PATH, so name the operator's binary by
its path.

Exit codes:
  0  nothing refused
  1  one or more `refused:` lines printed
  2  usage error
"""

from __future__ import annotations

import argparse
import os
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

PLACEHOLDER = re.compile(r'<(?![!/]|https?:)([A-Za-z`][^<>\n]*)>')
FENCE = re.compile(r'^\s*(`{3,}|~{3,})')
CODE_SPAN = re.compile(r'(?<!`)(`+)(?!`)(.+?)(?<!`)\1(?!`)', re.DOTALL)
OPERATORS = {'&&', '||', '|', ';', '&', '(', ')', '>', '<', '>>', '<<', '2>', '>&'}
VERB_WORD = re.compile(r'[a-z][a-z0-9-]*$')
GO_FLAG = re.compile(r'^ {1,4}-([A-Za-z0-9][\w.-]*)', re.MULTILINE)
CASE_ARM = re.compile(r'^\s*\(?\s*(-[\w-]+(?:=\*)?(?:\s*\|\s*-[\w-]+(?:=\*)?)*)\s*\)', re.MULTILINE)
SCRIPT_DIRS = ('scripts', 'app/scripts')
PROBE_TIMEOUT = 10
MAX_VERB_WORDS = 3


class Report:
    def __init__(self) -> None:
        self.refused: list[str] = []
        self.unchecked: list[str] = []

    def refuse(self, line: str) -> None:
        if line not in self.refused:
            self.refused.append(line)

    def note(self, line: str) -> None:
        if line not in self.unchecked:
            self.unchecked.append(line)


def code_commands(message: str) -> list[tuple[str, str]]:
    """Return (label, text) for each inline code span and fenced line."""
    out: list[tuple[str, str]] = []
    prose: list[str] = []
    fence: str | None = None
    pending = ''
    for line in message.split('\n'):
        opener = FENCE.match(line)
        if fence is None:
            if opener:
                fence = opener.group(1)[0] * len(opener.group(1))
                prose.append('')
            else:
                prose.append(line)
            continue
        if opener and opener.group(1).startswith(fence):
            fence = None
            prose.append('')
            continue
        prose.append('')
        if line.endswith('\\'):
            pending += line[:-1] + ' '
            continue
        text = (pending + line).strip()
        pending = ''
        if text:
            out.append(('fenced line', text))
    index = 0
    for match in CODE_SPAN.finditer('\n'.join(prose)):
        index += 1
        out.append((f'code span {index}', match.group(2).replace('\n', ' ').strip()))
    return out


def split_words(text: str) -> list[str]:
    lexer = shlex.shlex(text, posix=True, punctuation_chars=True)
    lexer.whitespace_split = True
    lexer.commenters = ''
    return list(lexer)


def split_commands(words: list[str]) -> list[list[str]]:
    commands: list[list[str]] = [[]]
    for word in words:
        if word in OPERATORS:
            commands.append([])
        else:
            commands[-1].append(word)
    return [c for c in commands if c]


def expand_home(word: str, home: str) -> str:
    for prefix in ('~/', '$HOME/', '${HOME}/'):
        if word.startswith(prefix):
            return home.rstrip('/') + '/' + word[len(prefix):]
    return word


def check_path(word: str, home: str, report: Report) -> None:
    candidate = word.split('=', 1)[1] if word.startswith('-') and '=' in word else word
    if not re.match(r'(/|~/|\$\{?\w+\}?/)', candidate):
        return
    expanded = expand_home(candidate, home)
    if '$' in expanded or any(c in expanded for c in '*?['):
        report.note(f'unchecked: path {candidate} holds a variable or glob')
        return
    if not expanded.startswith('/'):
        return
    if not os.path.exists(expanded):
        report.refuse(f"refused: path {candidate} doesn't exist on this host")


def probe_flags(binary: str, verbs: list[str], cache: dict) -> set[str] | str:
    """Return the flags `<binary> <verbs> -h` lists, or why none were read."""
    key = (binary, tuple(verbs))
    if key in cache:
        return cache[key]
    with tempfile.TemporaryDirectory(prefix='checkpoint-probe.') as empty:
        env = {'PATH': '/usr/bin:/bin', 'HOME': empty, 'TMPDIR': empty}
        try:
            done = subprocess.run(
                [binary, *verbs, '-h'], env=env, cwd=empty, stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=PROBE_TIMEOUT)
        except subprocess.TimeoutExpired:
            result: set[str] | str = f'did not answer -h within {PROBE_TIMEOUT}s'
        except OSError as error:
            result = f'could not run ({error.strerror})'
        else:
            names = set(GO_FLAG.findall(done.stdout.decode('utf-8', 'replace')))
            result = names | {'h', 'help'} if names else 'lists no flags for -h'
    cache[key] = result
    return result


def check_freesided(words: list[str], home: str, report: Report, cache: dict) -> None:
    program = expand_home(words[0], home)
    if '/' in program:
        binary = program
        if not os.path.exists(binary):
            # check_path refuses a missing absolute or home path.
            if not binary.startswith('/'):
                report.note(f'unchecked: freesided flags, since {words[0]} is not in this directory')
            return
    else:
        found = shutil.which(program)
        if found is None:
            report.note('unchecked: freesided flags, since no freesided is on PATH')
            return
        binary = found
    verbs: list[str] = []
    for word in words[1:]:
        if len(verbs) == MAX_VERB_WORDS or not VERB_WORD.match(word):
            break
        verbs.append(word)
    named = ' '.join(['freesided', *verbs])
    flags = probe_flags(binary, verbs, cache)
    if isinstance(flags, str):
        report.refuse(f'refused: {named} {flags}; check the verb')
        return
    for word in words[1 + len(verbs):]:
        if word == '--':
            break
        if not word.startswith('-') or word == '-' or re.match(r'-\d', word):
            continue
        name = word.lstrip('-').split('=', 1)[0]
        if name not in flags:
            report.refuse(f"refused: {named} doesn't accept {word.split('=', 1)[0]}")


def repository_script(word: str, home: str, repo: Path) -> Path | None:
    if not word.endswith('.sh'):
        return None
    expanded = expand_home(word, home)
    path = Path(expanded) if expanded.startswith('/') else repo / expanded
    resolved = Path(os.path.realpath(path))
    for directory in SCRIPT_DIRS:
        base = Path(os.path.realpath(repo / directory))
        if resolved.parent == base:
            return resolved
    return None


def script_options(path: Path) -> set[str]:
    options: set[str] = set()
    for arm in CASE_ARM.findall(path.read_text(encoding='utf-8', errors='replace')):
        for option in arm.split('|'):
            options.add(re.sub(r'=\*$', '', option.strip()))
    return options


def check_script(words: list[str], script: Path, repo: Path, report: Report) -> None:
    named = os.path.relpath(script, os.path.realpath(repo))
    if not script.is_file():
        report.refuse(f"refused: repository script {named} doesn't exist")
        return
    options = script_options(script)
    flags = [w for w in words if w.startswith('-') and w != '-']
    if not options:
        if flags:
            report.note(f'unchecked: options of {named}, which has no option arms')
        return
    for word in flags:
        option = word.split('=', 1)[0]
        if option not in options:
            report.refuse(f"refused: {named} doesn't accept {option}")


def check_command(words: list[str], home: str, repo: Path, report: Report, cache: dict) -> None:
    while words and (re.match(r'\w+=', words[0]) or words[0] in ('env', 'time', 'nohup')):
        words = words[1:]
    if words and words[0] in ('bash', 'sh') and len(words) > 1:
        words = words[1:]
    if not words:
        return
    if os.path.basename(words[0]) == 'freesided':
        check_freesided(words, home, report, cache)
        return
    script = repository_script(words[0], home, repo)
    if script is not None:
        check_script(words[1:], script, repo, report)
    elif words[0].endswith('.sh'):
        report.note(f'unchecked: options of {words[0]}, which is not a script under --repo')


def check(message: str, home: str, repo: Path) -> Report:
    report = Report()
    for match in PLACEHOLDER.finditer(message):
        report.refuse(f'refused: placeholder {match.group(0)} is still in the message')
    cache: dict = {}
    for label, text in code_commands(message):
        if PLACEHOLDER.search(text):
            continue  # refused above; its words aren't a command yet
        try:
            words = split_words(text)
        except ValueError:
            report.note(f'unchecked: {label}, which shlex cannot split')
            continue
        for word in words:
            check_path(word, home, report)
        for command in split_commands(words):
            check_command(command, home, repo, report, cache)
    return report


def main() -> int:
    parser = argparse.ArgumentParser(description='Check a filled checkpoint message on stdin.')
    parser.add_argument('--repo', default=str(Path(__file__).resolve().parent.parent),
                        help='checkout whose shell scripts are read (default: this one)')
    args = parser.parse_args()
    if sys.stdin.isatty():
        parser.error('pipe the filled checkpoint message on stdin')
    message = sys.stdin.read()
    report = check(message, os.environ.get('HOME', ''), Path(args.repo))
    for line in report.refused + report.unchecked:
        print(line)
    return 1 if report.refused else 0


if __name__ == '__main__':
    sys.exit(main())
