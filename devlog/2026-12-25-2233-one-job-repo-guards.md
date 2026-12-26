# One Job for the Always-On Checks, With No Build Cache

Decision note for #5052. The seven checks every pull request gets now run in
one `repo-guards` job, through `scripts/run-repo-guards.sh`.

## Decisions

### Speed Up the Scan, Not Restore a Cache

Chose to make the credential-literal scan cheaper and keep compiling the
scanner from scratch, over restoring a Go build cache or a prebuilt scanner,
for two reasons:

- **The scan was the larger cost.** Measured at `fc2f76b45` on an Apple M6
  with four Go processes, a cold build took 2.5 s and the scan of 6,832
  tracked files took 6.5 to 8.7 s, one file at a time. A perfect cache could
  save only the 2.5 s.
- **A cache would let a pull request choose the scanner.** A cache lookup
  tries the pull request's own scope before `main`'s
  (`devlog/2026-10-24-1753-swift-build-cache.md`). A pull request could
  therefore write a doctored compiled package, or a doctored binary, that a
  later run of its own check restores. Building from the checked-out source
  keeps the scanner's code in the diff a reviewer reads.

Scanning in parallel wasn't enough. In the pull request's first hosted run the
check took 16 s against a 12 s target, because the scan's CPU time was
unchanged and it now shares the runner with the history fetch. Five of the 12
rules start with a word boundary or an alternation, so Go's regular expression
engine has no literal prefix to search for and steps through every byte; those
five took 7 of the scan's 7.4 CPU seconds.

So the scanner skips a rule on a file that lacks text every match must
contain, such as `xox` for a Slack token. It derives that text from the rule's
own pattern, over a hand-written list beside the rules, because a list could
drift from a changed rule and hide a credential. A pattern that guarantees no
such text always runs. One regular expression that joins the five rules was
also tried, and it saved only about a fifth.

Revisit when the scanner gains third-party dependencies or its build outgrows
the scan.

### One Job That Reports Seven Results

Chose one job that runs the checks at the same time over seven jobs, because
the organization's plan caps concurrent Linux jobs, and each job's slot
delayed other pull requests. Four of the seven also fetched the whole history,
7 to 10 s each.

The cost is that `required` now sees one result instead of seven. So the
runner collects each check's exit status on its own and counts a check with no
recorded result as failed. It also names each failure in an annotation and the
step summary.
