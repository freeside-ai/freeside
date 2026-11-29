#!/usr/bin/env python3
"""Refuse a proof issue whose Acceptance clauses lack their four fields.

Every Acceptance clause of a proof unit says what it claims, why only a live
run shows it, what the host must have, and who acts (docs/coordination.md,
Proof Units). This check reads a proof issue's body and refuses it when a
clause lacks one of those, so a proof isn't ready, and no exit run starts on
it, until each question has an answer (#3846).

Usage, from the repository root:

  gh issue view <n> --repo freeside-ai/freeside --json body --jq .body |
    python3 -I scripts/check-proof-clauses.py

How it reads the body:

- A clause is a top-level list item under the one `Acceptance` heading, up
  to the next heading of the same or a higher level. Its text is the claim.
- A field is a list item nested under a clause, starting with exactly
  `Why live:`, `Host:`, `Actor:`, or `Replaced by:`. A value may wrap onto
  indented lines.
- Prose between list items is ignored.

What it refuses, one `refused:` line per problem, naming the clause by its
number and first words:

- A clause with no text.
- A missing, empty, or repeated `Why live:`, `Host:`, or `Actor:`, one that
  is still a `<placeholder>`, or a repeated `Replaced by:`.
- An `Actor:` entry, between commas, other than `owner's judgment`,
  `owner's authority`, `owner's device (iPhone)`, `owner's device (Mac)`,
  or `agent`. A curly apostrophe counts as a straight one.
- A `Replaced by:` line with no `#N`, or one written in another form, such
  as `Replaced By`, which a reader would take for a replacement.
- A checkbox nested under a clause: a clause written there would pass unseen.
- A body with no Acceptance heading, more than one, or no clause under it.
- A line under Acceptance whose structure it doesn't read: a code fence, an
  HTML tag or comment, a block quote, a table row, or an indented heading,
  alone on the line or after a list marker. A clause hidden in one would
  otherwise pass unseen.

It always prints one `summary:` line last: the clauses, how many carry a
valid `Replaced by:` line, and how many name the owner as an actor.

What it never does: read the forge, so it can't tell whether a substitute
has merged; judge whether a field is right, only that it is there; or write
anything.

Exit codes:
  0  nothing refused
  1  one or more `refused:` lines printed
  2  usage error
"""

from __future__ import annotations

import argparse
import re
import sys
from dataclasses import dataclass, field

HEADING = re.compile(r' {0,3}(#{1,6})(?:\s+(.*?))?(?:\s+#+)?\s*$')
ITEM = re.compile(r'( *)([-*+]|\d{1,9}[.)])(?:( +)(.*))?$')
CHECKBOX = re.compile(r'\[[ xX]\](?:\s+|$)')
FIELD = re.compile(r'(Why live|Host|Actor|Replaced by):\s*(.*)$')
MARKERS = re.compile(r'(?:\s*(?:[-*+]|\d{1,9}[.)])(?=\s))+\s+(?:\[[ xX]\]\s+)?')
PLACEHOLDER = re.compile(r'<[^<>]*>')
LOOSE_REPLACED = re.compile(r'[*_`]*replaced by\b', re.I)
LOOSE_LINE = re.compile(r'\s+[*_`]*replaced by[*_`]*:', re.I)
UNREADABLE = re.compile(r'\s*(?:>|\||`{3}|~{3}|<(?!https?:))')
ISSUE = re.compile(r'(?<![\w/])#[1-9]\d*\b')

REQUIRED = ('Why live', 'Host', 'Actor')
OWNER = ("owner's judgment", "owner's authority",
         "owner's device (iPhone)", "owner's device (Mac)")
ACTORS = (*OWNER, 'agent')
NAME_WORDS = 8


@dataclass
class Clause:
    text: str
    content_indent: int
    fields: dict[str, list[str]] = field(default_factory=dict)
    loose_replaced: bool = False

    def value(self, label: str) -> str:
        return ' '.join(self.fields.get(label, []))

    def actors(self) -> list[str]:
        value = self.value('Actor').replace('’', "'").replace('`', '')
        return [entry.strip() for entry in value.rstrip(' .').split(',')]


def acceptance_lines(body: str) -> tuple[list[str], list[str]]:
    """Return (the section's lines, refusals)."""
    lines = [line.expandtabs(4) for line in body.splitlines()]
    starts = []
    for number, line in enumerate(lines):
        heading = HEADING.match(line)
        if heading and (heading.group(2) or '').casefold() == 'acceptance':
            starts.append((number, len(heading.group(1))))
    if not starts:
        return [], ['refused: the body has no Acceptance heading']
    if len(starts) > 1:
        return [], ['refused: the body has more than one Acceptance heading']
    start, level = starts[0]
    section = []
    for line in lines[start + 1:]:
        heading = HEADING.match(line)
        # An indented heading may sit inside a list item, so it doesn't end the
        # section; read_clauses refuses it.
        if heading and len(heading.group(1)) <= level and line.startswith('#'):
            break
        section.append(line)
    return section, []


def read_clauses(section: list[str]) -> tuple[list[Clause], list[str]]:
    """Return (the clauses, refusals for lines whose structure is not read)."""
    clauses: list[Clause] = []
    refusals: list[str] = []
    clause: Clause | None = None  # the clause a nested line belongs to
    label: str | None = None  # the field a wrapped line continues
    after_blank = False
    for line in section:
        if not line.strip():
            after_blank = True
            label = None
            continue
        if (UNREADABLE.match(line) or UNREADABLE.match(MARKERS.sub('', line, count=1))
                or '<!--' in line or (HEADING.match(line) and line.startswith(' '))):
            refusals.append('refused: a line under Acceptance this check does not read: '
                            + ' '.join(line.split()[:NAME_WORDS]))
        item = ITEM.match(line)
        if item:
            indent = len(item.group(1))
            text = CHECKBOX.sub('', item.group(4) or '', count=1) if item.group(4) else ''
            named = FIELD.match(item.group(4) or '')
            # A field may sit two spaces in under a clause of any marker width;
            # any other item is nested only where Markdown nests it.
            nested = clause is not None and (
                indent >= clause.content_indent or (named and indent >= 2))
            if not nested:
                spaces = len(item.group(3) or ' ')
                # Five or more spaces open an indented code block, so the
                # content starts one space after the marker.
                content = indent + len(item.group(2)) + (spaces if spaces < 5 else 1)
                clause = Clause(text, content)
                clauses.append(clause)
                label = None
            elif named:
                label = named.group(1)
                clause.fields.setdefault(label, []).append(named.group(2).strip())
            else:
                label = None
                if text != (item.group(4) or ''):
                    refusals.append('refused: a checkbox nested under a clause, which '
                                    'would hide it: ' + ' '.join(text.split()[:NAME_WORDS]))
                if LOOSE_REPLACED.match(text):
                    clause.loose_replaced = True
        elif HEADING.match(line) or (after_blank and len(line) - len(line.lstrip()) < 2):
            clause = label = None
        elif clause is not None and LOOSE_LINE.match(line):
            clause.loose_replaced = True
        elif clause is not None and label is not None:
            values = clause.fields[label]
            values[-1] = f'{values[-1]} {line.strip()}'.strip()
        after_blank = False
    return clauses, refusals


def check_clause(clause: Clause) -> list[str]:
    problems = []
    if not clause.text.strip():
        problems.append('no claim')
    for label in REQUIRED:
        if label not in clause.fields:
            problems.append(f'no `{label}:` line')
        elif not any(clause.fields[label]):
            problems.append(f'an empty `{label}:` line')
        elif PLACEHOLDER.fullmatch(clause.value(label)):
            problems.append(f'a placeholder in the `{label}:` line')
    for label, values in clause.fields.items():
        if len(values) > 1:
            problems.append(f'more than one `{label}:` line')
    if any(clause.fields.get('Actor', [])):
        for actor in clause.actors():
            if actor == "owner's device":
                problems.append("`owner's device` with no (iPhone) or (Mac)")
            elif actor not in ACTORS:
                problems.append(f'an actor outside the four: `{actor}`')
    if 'Replaced by' in clause.fields and not ISSUE.search(clause.value('Replaced by')):
        problems.append('a `Replaced by:` line with no #N')
    if clause.loose_replaced:
        problems.append('a replacement line not written as `Replaced by:`')
    return problems


def check(body: str) -> list[str]:
    """Return the report's lines: each refusal, then the summary."""
    section, report = acceptance_lines(body)
    clauses, refusals = read_clauses(section)
    report += refusals
    if not clauses and not report:
        report.append('refused: the Acceptance heading has no clause under it')
    for number, clause in enumerate(clauses, start=1):
        words = ' '.join(clause.text.split()[:NAME_WORDS])
        report += [f'refused: clause {number} ({words}): {problem}'
                   for problem in check_clause(clause)]
    replaced = sum(bool(ISSUE.search(c.value('Replaced by'))) for c in clauses)
    owner = sum(any(actor in OWNER for actor in c.actors()) for c in clauses)
    report.append(f'summary: {len(clauses)} clauses, {replaced} marked replaced, '
                  f'{owner} with an owner actor')
    return report


def main() -> int:
    parser = argparse.ArgumentParser(description="Check a proof issue's body on stdin.")
    parser.parse_args()
    if sys.stdin.isatty():
        parser.error("pipe the proof issue's body on stdin")
    report = check(sys.stdin.buffer.read().decode('utf-8', 'replace'))
    print('\n'.join(report))
    return 1 if any(line.startswith('refused:') for line in report) else 0


if __name__ == '__main__':
    sys.exit(main())
