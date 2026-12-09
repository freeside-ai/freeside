# A YAML Comment Change Isn't Drift

## Bottom Line

Chose to record each audited workflow and local action YAML file in the
workflow audit evidence with its YAML comments removed, and to use that
form only when `gopkg.in/yaml.v3` confirms the removal changes nothing
else, over comparing parsed documents (#4369, plan revision 151). A change
to comments alone now leaves `workflow_audit_digest` unchanged, so it no
longer stops publication at `trust_profile_drift`. Two versions of a file
get one digest only when they are byte-identical outside YAML comments.

## Why

#3475's exit run stopped both ready candidates at `trust_profile_drift`
after PR #4361 reworded two lines of a YAML comment in
`.github/workflows/scripts-ci.yml`. No key, value, or `run:` text changed,
yet publication waited on a stop-and-start re-onboarding and a Rerun trust
evaluation on each card. The evidence carried each file's blob SHA and raw
bytes, so any byte moved the digest.

## The Rule

- **Removed:** a line holding only whitespace and a comment, with its line
  ending; a comment after content, with the whitespace before it.
- **Kept:** every other byte, including blank lines, indentation, and
  trailing whitespace on a line with no comment.
- **Checked, not trusted:** the auditor decodes the file before and after
  the removal and compares the node trees on kind, style, tag, anchor,
  alias, value, and column. It uses the comment-free form, with no blob
  SHA, only when both decode as exactly one document and the trees match.
  Otherwise the evidence keeps the raw bytes and blob SHA. Each entry names
  its `form`, so a file that moves between forms drifts.
- **Scope:** workflows, and files under `.github/actions/` whose names end
  in `.yml` or `.yaml`. Other action files stay raw. The audit's derived
  facts and the `issue_comment` and `issues` closure digests keep reading
  raw bytes, so a comment edit to a listed workflow still pauses comments
  and filings until the owner re-onboards; it no longer stops publication.

The removal pass is lexical and deliberately simple: it skips the body of
anything that looks like a block scalar and skips quoted spans on the line;
an unmatched quote, such as an apostrophe in a plain scalar, hides the rest
of its line. A wrong guess either keeps a comment (safe: edits to it still
drift) or removes scalar text, which changes a node's value, fails the tree
check, and leaves the file raw. Every workflow in this repository reached
the comment-free form when the rule landed; the remaining `#` lines in them
are shell comments inside `run:` blocks.

## Rejected

- **Parsed-document equality.** It would trust that yaml.v3 agrees with
  GitHub's parser on every construct. Byte identity outside removed spans
  narrows that trust to one question: what is a comment.
- **Keeping v2 profiles valid.** The evidence moved from
  `freeside-workflow-audit/v2` to `v3`, so every profile approved under v2
  drifts once after the upgrade and the owner re-onboards each onboarded
  repository once. Avoiding that would need a second digest in `domain`
  and `store`, and those profiles would stay comment-sensitive until
  re-approved anyway. No stored profile becomes unreadable: a profile holds
  only the digest.
- **Ignoring shell comments in `run:` blocks.** That needs shell parsing;
  they keep drifting.

## Refute-First Findings

A fresh-context reviewer and the author tried to find two file versions
that GitHub runs differently but that share evidence. None found: equal
evidence needs equal comment-free bytes and, for each version, a yaml.v3
tree equal to the comment-free one, so a bypass needs yaml.v3 and GitHub's
parser to disagree on what a comment is.

- **Confirmed and fixed: no test pinned the comment-free form through a
  block scalar or a quoted `#`.** With block-scalar or quote tracking
  disabled, the tamper tests still passed, because the tree check sent the
  file to raw, and three of this repository's workflows would have
  silently dropped to raw and drifted on every comment edit again.
  `TestYAMLCommentRemovalKeepsEveryOtherByte` now covers both and fails
  under either mutation.
- **Confirmed and fixed: the plan overclaimed.** Section 5.5 now says a
  comment edit to an `issue_comment` or `issues` workflow still pauses
  comments and filings, since those digests read raw bytes.
- **Allowed by decision: a `.yml` file under `.github/actions/` read as
  something other than YAML** (a script run as `bash x.yml`, a data file a
  step reads, a `hashFiles` cache key) can change behavior through a
  comment. The audit already leaves the scripts a workflow runs uncovered
  (Section 5.5), and this is the same gap.
- **Disproved by a check:** facts and closure digests read raw bytes, since
  the evidence copy is made after they are computed; a non-YAML file never
  takes the comment-free form (the extension test is exact); a file can't
  change form without drifting (the `form` field and the raw SHA differ); a
  lexer guess that strips scalar text fails the tree check on value or
  column; a comment line inside a multi-line plain scalar, or less indented
  inside a block scalar, makes yaml.v3 fail and the file stays raw;
  U+2028 and NEL breaks fail closed and `\r` is refused; directives,
  document ends, flow collections, explicit keys, tags, and anchors before
  a comment pass the check correctly. Fuzzing the removal (about 3.7
  million inputs seeded from this repository's workflows) found no panic
  and no accepted result that the tree check rejects or that changes on a
  second pass.

Revisit when GitHub publishes a YAML parser behavior that differs from
yaml.v3 on what a comment is, or when #3140's accepted-surface comparison
lands and could subsume this rule.
