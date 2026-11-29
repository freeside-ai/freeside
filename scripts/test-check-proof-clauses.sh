#!/usr/bin/env bash
# check-proof-clauses.py on synthetic issue bodies and on the example in the
# real docs/coordination.md, so the rule and its checker can't drift apart.
# No network.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
python3 -I -B - "$root" <<'PY'
from pathlib import Path
import re
import subprocess
import sys
import unittest

root = Path(sys.argv[1])
script = root / 'scripts/check-proof-clauses.py'

WHY = '  - Why live: no test, fixture pass, or rehearsal shows it.'
HOST = '  - Host: none'
ACTOR = '  - Actor: agent'
CLAUSE = '\n'.join(['- [ ] The daemon opens the card.', WHY, HOST, ACTOR])


def body(*parts, heading='### Acceptance'):
    return '\n'.join(['### Objective', '', '- [ ] Not a clause.', '', heading, '',
                      *parts, '', '### Dependencies', '', '- not a clause either', ''])


def clause(**fields):
    lines = ['- [ ] The daemon opens the card.']
    lines += [f'  - {label.replace("_", " ")}: {value}' for label, value in fields.items()]
    return '\n'.join(lines)


class CheckProofClauses(unittest.TestCase):
    def check(self, text, *arguments):
        done = subprocess.run([sys.executable, '-I', '-B', str(script), *arguments],
                              input=text.encode(), capture_output=True, timeout=30)
        lines = done.stdout.decode().splitlines()
        refused = [line for line in lines if line.startswith('refused: ')]
        if done.returncode != 2:
            self.assertEqual(done.returncode, 1 if refused else 0, lines)
            self.assertTrue(lines[-1].startswith('summary: '), lines)
            self.assertEqual(len(lines), len(refused) + 1, lines)
        return done.returncode, refused, lines[-1] if lines else ''

    def accept(self, text, summary):
        _, refused, last = self.check(text)
        self.assertEqual(refused, [])
        self.assertEqual(last, f'summary: {summary}')

    def refuse(self, text, *problems):
        _, refused, _ = self.check(text)
        self.assertEqual(refused, [f'refused: {problem}' for problem in problems])

    def test_complete_clause_passes(self):
        self.accept(body(CLAUSE), '1 clauses, 0 marked replaced, 0 with an owner actor')

    def test_empty_claim_is_refused(self):
        for opening in ('- [ ]', '- [ ] ', '-'):
            self.refuse(body('\n'.join([opening, WHY, HOST, ACTOR])), 'clause 1 (): no claim')

    def test_unfilled_template_line_is_refused(self):
        self.refuse(body(clause(Why_live='<why no test shows it>', Host='none', Actor='agent')),
                    'clause 1 (The daemon opens the card.): '
                    'a placeholder in the `Why live:` line')

    def test_loosely_written_replacement_is_refused(self):
        for line in ('Replaced by #42', 'Replaced By: #42', '**Replaced by:** #42',
                     '`Replaced by:` #42'):
            self.refuse(body(CLAUSE, f'  - {line} once merged'),
                        'clause 1 (The daemon opens the card.): '
                        'a replacement line not written as `Replaced by:`')

    def test_replacement_outside_a_list_item_is_refused(self):
        for line in ('  Replaced by: #42', '    Replaced by: the importer test'):
            for gap in ([], ['']):
                self.refuse(body(CLAUSE, *gap, line),
                            'clause 1 (The daemon opens the card.): '
                            'a replacement line not written as `Replaced by:`')

    def test_nested_checkbox_is_refused(self):
        self.refuse(body(CLAUSE, '  - [ ] A second claim.'),
                    'a checkbox nested under a clause, which would hide it: A second claim.')

    def test_structure_after_a_list_marker_is_refused(self):
        for line in ('- ```', '- <details hidden>', '  - ```', '- > quoted'):
            _, refused, _ = self.check(body(CLAUSE, line))
            self.assertIn('refused: a line under Acceptance this check does not read: '
                          + line.strip(), refused, line)

    def test_indented_heading_is_refused_and_hides_no_clause(self):
        _, refused, _ = self.check(body(CLAUSE, '', '  ## Note', '', '- [ ] A second claim.'))
        self.assertIn('refused: a line under Acceptance this check does not read: ## Note',
                      refused)
        self.assertIn('refused: clause 2 (A second claim.): no `Actor:` line', refused)

    def test_documented_example_passes(self):
        text = (root / 'docs/coordination.md').read_text()
        section = re.search(r'^## Proof Units\n(.*?)^## ', text, re.S | re.M).group(1)
        template, example = re.findall(r'^```markdown\n(.*?)^```$', section, re.S | re.M)
        self.accept(body(example), '2 clauses, 0 marked replaced, 1 with an owner actor')
        # The template differs from a clause only in its unfilled values.
        self.assertEqual(re.findall(r'^  - ([\w ]+):', template, re.M), ['Why live', 'Host', 'Actor'])
        for actor in ("owner's judgment", "owner's authority", "owner's device (iPhone)",
                      "owner's device (Mac)", 'agent'):
            self.assertIn(actor, template)
            self.accept(body(clause(Why_live='x', Host='none', Actor=actor)),
                        f'1 clauses, 0 marked replaced, {int(actor != "agent")} with an owner actor')

    def test_each_missing_or_empty_field_is_named(self):
        for label in ('Why live', 'Host', 'Actor'):
            kept = [line for line in CLAUSE.split('\n') if f'- {label}:' not in line]
            with self.subTest(label):
                self.refuse(body(*kept),
                            f'clause 1 (The daemon opens the card.): no `{label}:` line')
                self.refuse(body(*kept, f'  - {label}:'),
                            f'clause 1 (The daemon opens the card.): an empty `{label}:` line')

    def test_repeated_field_is_refused(self):
        self.refuse(body(CLAUSE, "  - Actor: owner's judgment"),
                    'clause 1 (The daemon opens the card.): more than one `Actor:` line',
                    "clause 1 (The daemon opens the card.): an actor outside the four: "
                    "`agent owner's judgment`")

    def test_refusal_names_the_clause(self):
        second = '- [ ] One two three four five six seven eight nine.'
        self.refuse(body(CLAUSE, second, WHY, HOST),
                    'clause 2 (One two three four five six seven eight): no `Actor:` line')

    def test_actors(self):
        for actor, problem in (
                ('operator', 'an actor outside the four: `operator`'),
                ('owner', 'an actor outside the four: `owner`'),
                ('agent, operator', 'an actor outside the four: `operator`'),
                ("owner's device (iPad)", "an actor outside the four: `owner's device (iPad)`"),
                ("owner's device", "`owner's device` with no (iPhone) or (Mac)"),
                ("agent, owner’s device", "`owner's device` with no (iPhone) or (Mac)")):
            with self.subTest(actor):
                self.refuse(body(clause(Why_live='x', Host='none', Actor=actor)),
                            f'clause 1 (The daemon opens the card.): {problem}')

    def test_several_actors_on_one_line(self):
        actors = "`owner’s judgment`, owner's authority, owner's device (iPhone), owner's device (Mac), agent."
        self.accept(body(clause(Why_live='x', Host='none', Actor=actors)),
                    '1 clauses, 0 marked replaced, 1 with an owner actor')

    def test_list_shapes(self):
        for marker in ('- [ ]', '- [x]', '- [X]', '-', '*', '+', '1.', '12)'):
            for indent in (2, 4):
                pad = ' ' * indent
                lines = [f'{marker} The daemon opens the card.', f'{pad}- Why live: x',
                         f'{pad}* Host: none', f'{pad}- Actor: agent']
                with self.subTest(marker=marker, indent=indent):
                    self.accept(body(*lines, '', *lines),
                                '2 clauses, 0 marked replaced, 0 with an owner actor')

    def test_prose_is_ignored(self):
        self.accept(body('Each is observed on the host:', '', CLAUSE, '', 'And then:', '', CLAUSE),
                    '2 clauses, 0 marked replaced, 0 with an owner actor')

    def test_nested_detail_is_not_a_clause(self):
        self.accept(body('- [ ] The daemon opens the card.', '  - Detail of the claim.',
                         WHY, HOST, ACTOR),
                    '1 clauses, 0 marked replaced, 0 with an owner actor')

    def test_wrapped_values(self):
        self.accept(body('- [ ] The daemon opens', '  the card.', '  - Why live:', '    no test shows it.',
                         HOST, "  - Actor: owner's judgment,", '    agent', '', '  A closing remark.'),
                    '1 clauses, 0 marked replaced, 1 with an owner actor')

    def test_crlf_and_deeper_headings(self):
        text = body(CLAUSE, '', '#### Part two', '', CLAUSE).replace('\n', '\r\n')
        self.accept(text, '2 clauses, 0 marked replaced, 0 with an owner actor')

    def test_unnested_clause_never_hides_under_another(self):
        # Each line is a sibling list item in Markdown, not a nested one.
        for line in (' - [ ] A second claim.', '  2. A second claim.'):
            first = CLAUSE if line.startswith(' -') else CLAUSE.replace('- [ ]', '1.', 1)
            with self.subTest(line):
                _, refused, last = self.check(body(first, line))
                self.assertEqual(len(refused), 3, refused)
                self.assertEqual(last, 'summary: 2 clauses, 0 marked replaced, 0 with an owner actor')

    def test_unnested_field_is_refused(self):
        _, refused, _ = self.check(body(*[line.strip() for line in CLAUSE.split('\n')]))
        self.assertEqual(len(refused), 12, refused)

    def test_field_after_prose_is_not_the_clause_above(self):
        _, refused, _ = self.check(body('- [ ] The daemon opens the card.', WHY, HOST, '',
                                        'Prose ends the list.', '', ACTOR))
        self.assertIn('refused: clause 1 (The daemon opens the card.): no `Actor:` line', refused)

    def test_unreadable_structure_is_refused(self):
        for line in ('```', '~~~', '> - [ ] quoted', '| a | b |', '<details>', '<!-- - [ ] hidden',
                     'text <!-- hidden'):
            with self.subTest(line):
                self.refuse(body(CLAUSE, '', line),
                            f'a line under Acceptance this check does not read: {line}')

    def test_replaced_by(self):
        self.accept(body(CLAUSE, '  - Replaced by: #42 once merged', CLAUSE),
                    '2 clauses, 1 marked replaced, 0 with an owner actor')
        for value in ('', 'the importer test', 'other/repo#42', '#N once merged', '42'):
            with self.subTest(value):
                self.refuse(body(CLAUSE, f'  - Replaced by: {value}'),
                            'clause 1 (The daemon opens the card.): a `Replaced by:` line with no #N')

    def test_replaced_clause_keeps_its_fields(self):
        self.refuse(body('- [ ] The daemon opens the card.', WHY, HOST,
                         '  - Replaced by: #42 once merged'),
                    'clause 1 (The daemon opens the card.): no `Actor:` line')

    def test_acceptance_section(self):
        self.refuse('### Objective\n\n' + CLAUSE, 'the body has no Acceptance heading')
        self.refuse('', 'the body has no Acceptance heading')
        self.refuse(body('Nothing listed.'), 'the Acceptance heading has no clause under it')
        self.refuse(body(CLAUSE, '', '### Acceptance', '', CLAUSE),
                    'the body has more than one Acceptance heading')
        # A higher heading ends the section, so its list isn't Acceptance.
        self.accept(body(CLAUSE, '', '## Notes', '', '- [ ] Not a clause.'),
                    '1 clauses, 0 marked replaced, 0 with an owner actor')

    def test_list_in_another_section_is_not_acceptance(self):
        self.refuse(body('Nothing listed.', '', '### Notes', '', CLAUSE),
                    'the Acceptance heading has no clause under it')

    def test_usage_error(self):
        code, _, _ = self.check('', '--issue')
        self.assertEqual(code, 2)


unittest.main(argv=['check-proof-clauses'], verbosity=1)
PY
